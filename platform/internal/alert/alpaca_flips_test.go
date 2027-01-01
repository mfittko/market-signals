package alert

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// sessionBars falls by 0.25 per bar, and its bar at last jumps up, which is a buy flip. Three bars of the next session
// follow from next on.
func sessionBars(last, next time.Time) (out []marketdata.Candle) {
	price := 1000.0
	add := func(at time.Time, step float64) {
		out = append(out, marketdata.Candle{Time: at, Open: price, High: max(price, price+step) + 0.125, Low: min(price, price+step) - 0.125,
			Close: price + step, Volume: 1, Complete: true})
		price += step
	}
	for i := 499; i > 0; i-- {
		add(last.Add(-time.Duration(i)*5*time.Minute), -0.25)
	}
	add(last, 5)
	for i := range 3 {
		add(next.Add(time.Duration(i)*5*time.Minute), -0.25)
	}
	return out
}

// sessionStore holds sessionBars of SPY and of an instrument of oanda. Both are watched, and Pushover is on.
func sessionStore(t *testing.T, last, next time.Time) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	mustExec(t, d, `INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES ('ALP/SPY', 'Fund', 'funds', 'alpaca', 'SPY', 'etf')`)
	setFlipSettings(t, d, map[string]any{"watchers": "A/USD|M5,ALP/SPY|M5"})
	enablePushover(t, d, true)
	for _, inst := range []string{"A/USD", "ALP/SPY"} {
		if _, err := marketdata.Upsert(t.Context(), d, inst, "M5", sessionBars(last, next)); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestAFlipOfTheLastBarOfASessionIsNoNewsInTheNextOne(t *testing.T) {
	night := [2]time.Time{time.Date(2026, 12, 22, 20, 55, 0, 0, time.UTC), time.Date(2026, 12, 23, 14, 30, 0, 0, time.UTC)}
	weekend := [2]time.Time{time.Date(2026, 12, 18, 20, 55, 0, 0, time.UTC), time.Date(2026, 12, 21, 14, 30, 0, 0, time.UTC)}
	for _, c := range []struct {
		name    string
		bars    [2]time.Time
		evening []int   // the cycles after the close that run, 0 is the first one
		fresh   float64 // freshBars
		want    int     // messages of SPY
	}{
		{"a night", night, []int{0, 1}, 1, 1},
		{"a weekend", weekend, []int{0, 1}, 1, 1},
		{"a short day and a weekend", [2]time.Time{time.Date(2026, 11, 27, 17, 55, 0, 0, time.UTC), time.Date(2026, 11, 30, 14, 30, 0, 0, time.UTC)}, []int{0, 1}, 1, 1},
		{"off over a night", night, nil, 1, 0},
		{"off over a weekend", weekend, nil, 1, 0},
		{"only the second cycle after the close", night, []int{1}, 1, 1},
		{"only the third cycle after the close", night, []int{2}, 1, 0},
		{"the largest freshBars", night, []int{0}, math.MaxInt32, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := sessionStore(t, c.bars[0], c.bars[1])
			setFlipSettings(t, d, map[string]any{"freshBars": c.fresh})
			fund, oanda := &notifyJudge{}, &notifyJudge{}
			closed, next := c.bars[0].Add(5*time.Minute), c.bars[1].Add(5*time.Minute)
			var starts []time.Time
			for _, i := range c.evening {
				starts = append(starts, closed.Add(time.Duration(i)*5*time.Minute))
			}
			starts = append(starts, next, next.Add(5*time.Minute), next.Add(10*time.Minute))
			for _, start := range starts {
				cycle := scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute)}
				for _, h := range []scheduler.Hook{notifyHook(d, discard, oanda), AlpacaFlipHook(d, discard, &Notify{Judge: fund.judge, Location: time.UTC})} {
					if err := h.Run(t.Context(), cycle); err != nil {
						t.Fatal(err)
					}
				}
			}
			if sent := query(t, d, `SELECT alert_id FROM alert_deliveries WHERE alert_id LIKE 'ALP/%'`); len(sent) != c.want || fund.count() != c.want {
				t.Errorf("messages %q after %d questions to the filter, want %d", sent, fund.count(), c.want)
			}
			if oanda.count() != 1 { // the age of its flips still counts in bars
				t.Errorf("%d questions about the flip of oanda, want 1", oanda.count())
			}
		})
	}
}

func TestAnInstrumentThatIsRemovedDuringTheFilterLeavesNoSignal(t *testing.T) {
	last := time.Date(2026, 12, 22, 20, 55, 0, 0, time.UTC)
	d := sessionStore(t, last, last.Add(24*time.Hour))
	j := &notifyJudge{before: func(ctx context.Context, _ int) error {
		return db.Write(ctx, d, func(tx *sql.Tx) error { return marketdata.RemoveAlpacaMarket(ctx, tx, "SPY") })
	}}
	start := last.Add(5 * time.Minute)
	if err := AlpacaFlipHook(d, discard, &Notify{Judge: j.judge, Location: time.UTC}).
		Run(t.Context(), scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	left := query(t, d, `SELECT 'signal', time FROM signals UNION ALL SELECT 'snapshot', time FROM signal_snapshots UNION ALL SELECT 'message', alert_id FROM alert_deliveries`)
	if j.count() != 1 || len(left) != 0 {
		t.Errorf("after %d questions to the filter the store holds %q, want one question and nothing", j.count(), left)
	}
}
