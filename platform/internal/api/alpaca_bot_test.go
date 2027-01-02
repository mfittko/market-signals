package api

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// alpacaRig is a botRig with bots on ALP/AAPL and ALP/SPY in M5, and the bot of oanda is off. The bars of both are those of
// eventStore up to its sell flip, moved so that the flip is the bar at flip.
func alpacaRig(t *testing.T, oandaOff bool, flip time.Time) *botRig {
	t.Helper()
	r := newBotRig(t, botOpen)
	bars, err := marketdata.Recent(t.Context(), r.st.DB, "WTICO/USD", "M5", 521)
	if err != nil {
		t.Fatal(err)
	}
	bars = bars[:519]
	for i := range bars {
		bars[i].Time, bars[i].Complete = flip.Add(time.Duration(i-518)*5*time.Minute), true
	}
	addInstrument(t, r.st.DB, spy)
	addInstrument(t, r.st.DB, marketdata.Instrument{Symbol: aapl, Name: "Apple (AAPL, Test)", Market: "stocks", Source: marketdata.SourceAlpaca, ProviderSymbol: "AAPL", Kind: "stock"})
	r.alpacaBars(bars...)
	on := map[string]any{"enabled": true, "strategyName": "trend"}
	r.write(settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,ALP/AAPL|M5,ALP/SPY|M5", settings.OandaOff: oandaOff,
		"bot": map[string]any{"bots": map[string]any{}}})
	r.write(settings.FromAPI, map[string]any{"bot": map[string]any{"bots": map[string]any{"ALP/AAPL|M5": on, "ALP/SPY|M5": on}}})
	return r
}

func (r *botRig) alpacaBars(bars ...marketdata.Candle) {
	r.t.Helper()
	for _, symbol := range []string{aapl, "ALP/SPY"} {
		if _, err := marketdata.Upsert(r.t.Context(), r.st.DB, symbol, "M5", bars); err != nil {
			r.t.Fatal(err)
		}
	}
}

// flatBar is a bar at the close of the flip bar.
func flatBar(at time.Time) marketdata.Candle {
	return marketdata.Candle{Time: at, Open: 100, High: 100.1, Low: 99.9, Close: 100, Volume: 10, Complete: true}
}

// runAlpaca runs the step of the Alpaca bots in the cycle that follows the bar at bar.
func (r *botRig) runAlpaca(bar time.Time) {
	r.t.Helper()
	r.now = bar.Add(5*time.Minute + 110*time.Second)
	hook := AlpacaBotHook(r.st, r.llm, slog.New(slog.NewTextHandler(&r.logs, nil)), &r.skips, r.spreads, time.Second, func() time.Time { return r.now })
	if err := hook.Run(r.t.Context(), r.cycle()); err != nil {
		r.t.Fatal(err)
	}
}

// openLong opens a long position of symbol at the start of the bar at bar.
func (r *botRig) openLong(symbol string, price, stop float64, bar time.Time) {
	r.t.Helper()
	m5 := "M5"
	if _, err := ledger.Open(r.t.Context(), r.st.DB, "seed:"+symbol, ledger.OpenInput{Instrument: symbol, Granularity: &m5,
		Side: "long", Price: price, Notional: 100, Leverage: 1, Stop: stop}, bar); err != nil {
		r.t.Fatal(err)
	}
}

// The flip is at 12:00 New York on a Tuesday. An agent of an older store on the fund gets no run of the decision.
func TestABotOnAFundAndOnAStockDecidesAndBooks(t *testing.T) {
	flip := time.Date(2026, 1, 6, 17, 0, 0, 0, time.UTC)
	for _, off := range []bool{false, true} {
		r := alpacaRig(t, off, flip)
		if err := r.st.UpsertAgent(t.Context(), queue.Agent{ID: "fund", Name: "fund", Instrument: "ALP/SPY", Granularity: "M5", Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the second run repeats nothing
			r.runAlpaca(flip)
		}
		for symbol, entry := range map[string]float64{aapl: 99.9, "ALP/SPY": 99.97} {
			// the second trade is a little smaller, because the first one has paid its spread
			if r.count(`SELECT count(*) FROM ledger_positions WHERE instrument=? AND side='short' AND closed_at IS NULL AND leverage=1
				AND abs(entry_price-?)<1e-9 AND notional BETWEEN 99.9 AND 100 AND margin=notional`, symbol, entry) != 1 ||
				r.count(`SELECT count(*) FROM snapshots WHERE instrument=? AND event='flip' AND payload->>'$.feed'='alpaca' AND payload->>'$.volumeImpulse' IS NULL`, symbol) != 1 {
				t.Errorf("OANDA off %v: no trade of %s, rows %v", off, symbol, r.rows())
			}
		}
		if r.calls.Load() != 2 || r.count("SELECT count(*) FROM ledger_positions") != 2 || r.count("SELECT count(*) FROM runs") != 0 {
			t.Errorf("OANDA off %v: %d calls, rows %v", off, r.calls.Load(), r.rows())
		}
		next := flatBar(flip.Add(5 * time.Minute))
		next.High = 111 // the stop is 110
		r.alpacaBars(next)
		r.runAlpaca(next.Time)
		if r.calls.Load() != 2 || r.count("SELECT count(*) FROM ledger_trades WHERE close_reason='stop' AND close_price=110") != 2 {
			t.Errorf("OANDA off %v: the stop after %d calls, rows %v", off, r.calls.Load(), r.rows())
		}
	}
}

// The step calls botHook, because AlpacaStep would compare the past cycle with the clock.
func TestAnAlpacaBotWithoutTimeForTheModelKeepsTheFlipForTheNextBar(t *testing.T) {
	flip := time.Date(2026, 1, 6, 17, 0, 0, 0, time.UTC)
	r := alpacaRig(t, false, flip)
	r.now = flip.Add(5*time.Minute + 110*time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), botWriteTime+alpacaModelTime)
	defer cancel()
	if err := botHook(true, r.st, r.llm, slog.New(slog.NewTextHandler(&r.logs, nil)), &r.skips, r.spreads, time.Second,
		func() time.Time { return r.now }).Run(ctx, r.cycle()); err != nil {
		t.Fatal(err)
	}
	const snapshots = "SELECT count(*) FROM snapshots WHERE instrument LIKE 'ALP/%' AND event='flip'"
	if n := strings.Count(r.logs.String(), `reason="no time left for the model call"`); n != 2 || r.calls.Load() != 0 || r.count(snapshots) != 0 {
		t.Errorf("%d skips, %d calls, rows %v", n, r.calls.Load(), r.rows())
	}
	if got, want := r.lastSkip(&r.skips, aapl+"|M5"), skipOf(flip, "no time left for the model call"); got != want {
		t.Errorf("lastSkip %s, want %s", got, want)
	}
	next := flatBar(flip.Add(5 * time.Minute))
	r.alpacaBars(next)
	r.runAlpaca(next.Time)
	if r.calls.Load() != 2 || r.count(snapshots) != 2 || r.count("SELECT count(*) FROM ledger_positions") != 2 {
		t.Errorf("the next bar: %d calls, rows %v", r.calls.Load(), r.rows())
	}
}

// The flip is the last bar of a session. The position of the stock has lost more than 1%, which is an event of its own.
func TestABotDecidesNothingOnTheLastBarOfASession(t *testing.T) {
	day := func(month time.Month, d, hour, minute int) time.Time {
		return time.Date(2026, month, d, hour, minute, 0, 0, time.UTC)
	}
	for name, c := range map[string][2]time.Time{
		"a night":                 {day(1, 6, 20, 55), day(1, 7, 14, 30)},
		"a weekend":               {day(1, 9, 20, 55), day(1, 12, 14, 30)},
		"a short day and weekend": {day(11, 27, 17, 55), day(11, 30, 14, 30)},
	} {
		t.Run(name, func(t *testing.T) {
			r := alpacaRig(t, false, c[0])
			r.openLong(aapl, 105, 90, c[0])
			r.runAlpaca(c[0])
			if n := strings.Count(r.logs.String(), `reason="last bar of the session"`); n != 2 || r.count("SELECT count(*) FROM ledger_requests WHERE op='mark'") != 2 {
				t.Errorf("%d skips of the last bar, rows %v", n, r.rows())
			}
			r.exec("UPDATE ledger_positions SET entry_price=100") // no loss, so only the flip could be an event of the next session
			r.alpacaBars(flatBar(c[1]))
			r.runAlpaca(c[1])
			if r.calls.Load() != 0 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 || r.count("SELECT count(*) FROM ledger_positions") != 1 {
				t.Errorf("%d calls, rows %v", r.calls.Load(), r.rows())
			}
			if n := strings.Count(r.logs.String(), `reason="no event"`); n != 2 {
				t.Errorf("%d skips without an event in the next session, want 2", n)
			}
			if got := r.lastSkip(&r.skips, aapl+"|M5"); got != "null" {
				t.Errorf("normal skips only: lastSkip %s", got)
			}
		})
	}
}

// Both bots skip the bar of the flip. The next bar is stored for the stock only, whose skip replaces its own one.
func TestALaterSkipReplacesTheEarlierOneOfItsPairOnly(t *testing.T) {
	flip := time.Date(2026, 1, 6, 17, 0, 0, 0, time.UTC)
	r := alpacaRig(t, false, flip)
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: false})
	r.runAlpaca(flip)
	next := flatBar(flip.Add(5 * time.Minute))
	if _, err := marketdata.Upsert(t.Context(), r.st.DB, aapl, "M5", []marketdata.Candle{next}); err != nil {
		t.Fatal(err)
	}
	r.runAlpaca(next.Time)
	for symbol, bar := range map[string]time.Time{aapl: next.Time, "ALP/SPY": flip} {
		if got, want := r.lastSkip(&r.skips, symbol+"|M5"), skipOf(bar, "paid model calls are off"); got != want {
			t.Errorf("%s: lastSkip %s, want %s", symbol, got, want)
		}
	}
}

// At each part of the daily budget, the stop of a position of the fund is reached in the bar of the flip.
func TestTheBotsOfAlpacaStopAtTheirPartOfTheBudget(t *testing.T) {
	today := spendToday
	t.Cleanup(func() { spendToday = today })
	flip := time.Date(2026, 1, 6, 17, 0, 0, 0, time.UTC)
	for spent, calls := range map[float64]int32{7.9: 2, 8: 0, 10: 0} {
		spendToday = func(context.Context, *sql.DB, time.Time) (float64, float64, error) { return spent, 10, nil }
		r := alpacaRig(t, false, flip)
		r.openLong("ALP/SPY", 105, 101, flip)
		r.runAlpaca(flip)
		if r.calls.Load() != calls || r.count("SELECT count(*) FROM ledger_trades WHERE close_reason='stop' AND close_price=101") != 1 {
			t.Errorf("%v of 10 dollars: %d calls, want %d, rows %v", spent, r.calls.Load(), calls, r.rows())
		}
		if skipped := strings.Count(r.logs.String(), `reason="The daily budget for Alpaca instruments is used up"`); skipped != int(2-calls) {
			t.Errorf("%v of 10 dollars: %d skips", spent, skipped)
		}
		want := "null" // the bar has a decision
		if calls == 0 {
			want = skipOf(flip, "The daily budget for Alpaca instruments is used up")
		}
		if got := r.lastSkip(&r.skips, aapl+"|M5"); got != want {
			t.Errorf("%v of 10 dollars: lastSkip %s, want %s", spent, got, want)
		}
		r.write(settings.FromAPI, map[string]any{"bot": map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}})
		r.now = botFlipNow
		if err := r.run(); err != nil || r.calls.Load() != calls+1 {
			t.Errorf("%v of 10 dollars: %d calls with the bot of oanda, %v", spent, r.calls.Load(), err)
		}
	}
}
