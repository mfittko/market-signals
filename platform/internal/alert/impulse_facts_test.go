package alert

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// flatBars returns n bars that close at level with a range of half on each side, the last one opening at last. The
// final two carry ten times the volume and a rising body: an up impulse that closes body above level.
func flatBars(n int, step time.Duration, last time.Time, level, half, body float64) []marketdata.Candle {
	out := make([]marketdata.Candle, n)
	for i := range out {
		out[i] = marketdata.Candle{Time: last.Add(time.Duration(i-n+1) * step), Open: level, High: level + half, Low: level - half,
			Close: level, Volume: 1, Complete: true}
	}
	for i := n - 2; i < n; i++ {
		out[i].Open, out[i].Volume = level-body, 10
	}
	out[n-1].Close = level + body
	return out
}

// shift moves the prices of bars by v.
func shift(bars []marketdata.Candle, v float64) {
	for i := range bars {
		b := &bars[i]
		b.Open, b.High, b.Low, b.Close = b.Open+v, b.High+v, b.Low+v, b.Close+v
	}
}

// mirror reflects the prices of bars around 100, so an up impulse becomes a down impulse.
func mirror(bars []marketdata.Candle) []marketdata.Candle {
	out := make([]marketdata.Candle, len(bars))
	for i, b := range bars {
		b.Open, b.High, b.Low, b.Close = 200-b.Open, 200-b.Low, 200-b.High, 200-b.Close
		out[i] = b
	}
	return out
}

// notifyImpulse stores bars, runs the notify-on hook for the cycle that starts when the last bar closes and returns
// the one enqueued event. The judge must get no call.
func notifyImpulse(t *testing.T, d *sql.DB, inst, gran string, bars []marketdata.Candle) Event {
	t.Helper()
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": inst + "|" + gran, "impulseVolWindow": 1.0})
	enablePushover(t, d, true)
	if _, err := marketdata.Upsert(t.Context(), d, inst, gran, bars); err != nil {
		t.Fatal(err)
	}
	bar, err := domain.GranularityDuration(gran)
	if err != nil {
		t.Fatal(err)
	}
	start := bars[len(bars)-1].Time.Add(bar)
	j := &notifyJudge{}
	if err := notifyHook(d, discard, j).Run(t.Context(), scheduler.Cycle{Granularity: gran, Start: start, End: start.Add(bar)}); err != nil {
		t.Fatal(err)
	}
	if n := j.count(); n != 0 {
		t.Fatalf("judge calls %d, want 0", n)
	}
	events := query(t, d, `SELECT event FROM alert_deliveries`)
	if len(events) != 1 {
		t.Fatalf("delivery rows %q, want 1", events)
	}
	var ev Event
	if err := json.Unmarshal([]byte(events[0]), &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestImpulseEventCarriesTheFactsInBothDirections(t *testing.T) {
	const inst = "WTICO/USD"
	last := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	// A zigzag climb. Bar 300 of the day before holds the highest high, and bar 480 holds the day high.
	up := make([]marketdata.Candle, 520)
	for i := range up {
		c := 90 + 0.02*float64(i) + 0.09*float64(i%3)
		up[i] = marketdata.Candle{Time: last.Add(time.Duration(i-519) * 5 * time.Minute), Open: c - 0.05, High: c + 0.02, Low: c - 0.07,
			Close: c, Volume: 10, Complete: true}
	}
	up[300].High, up[480].High = 105, 101
	up[518].Volume, up[519].Volume = 40, 40

	for _, c := range []struct {
		name, row, facts string
		bars             []marketdata.Candle
	}{
		{"up", "10-01T09:00 volume-impulse buy 100.38 null alert volume impulse 1",
			"bull regime, ADX 24.3, VWAP +5.55 ATR, RSI 55.2, 3.63 ATR below day high, invalidation 100.02854", up},
		{"down", "10-01T09:00 volume-impulse sell 99.62 null alert volume impulse 1",
			"bear regime, ADX 24.3, VWAP -5.55 ATR, RSI 44.8, 3.63 ATR above day low, invalidation 99.97146", mirror(up)},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := testutil.DB(t)
			ev := notifyImpulse(t, d, inst, "M5", c.bars)
			want := decideImpulse(impulseInput{Instrument: inst, Granularity: "M5", Notify: true, Location: time.UTC,
				Settings: map[string]any{"impulseVolWindow": 1.0}}, c.bars[20:]).Event
			if ev.Message != want.Message+"\n"+c.facts {
				t.Errorf("message\n%s\nwant\n%s\n%s", ev.Message, want.Message, c.facts)
			}
			if ev.DeepLink != want.DeepLink || ev.ID() != want.ID() {
				t.Errorf("event %+v, want the link and id of %+v", ev, want)
			}
			wantRows(t, flipRows(t, d, inst), c.row)
		})
	}
}

// 09-30 23:59 to 10-01 23:59 on M1: the 1440 bars of the day and the one earlier bar that shows that the day is
// complete. The bars before 02:00 close at 98, and the 00:00 bar holds the day high of 101.
// The typical price of the 00:00 bar is (101 + 97.95 + 98) / 3 = 98.9833 and of the last bar 100.0133. The day VWAP is
// (98.9833 + 119*98 + 1318*100 + 10*100 + 10*100.0133) / (1438 + 20) = 145561.1167 / 1458 = 99.8362.
// The ATR is 0.1 again at the end of the day, so the close of 100.04 is (100.04 - 99.8362) / 0.1 = 2.04 ATR above the
// VWAP and (101 - 100.04) / 0.1 = 9.60 ATR below the day high. The invalidation is 100 - 3*0.1.
func TestImpulseDayFactsCoverTheWholeM1Day(t *testing.T) {
	last := time.Date(2026, 10, 1, 23, 59, 0, 0, time.UTC)
	bars := flatBars(1441, time.Minute, last, 100, 0.05, 0.04)
	shift(bars[:121], -2)
	bars[1].High = 101
	ev := notifyImpulse(t, testutil.DB(t), "WTICO/USD", "M1", bars)
	_, facts, _ := strings.Cut(ev.Message, "\n")
	if want := "bull regime, ADX 100.0, VWAP +2.04 ATR, RSI 100.0, 9.60 ATR below day high, invalidation 99.7"; facts != want {
		t.Fatalf("facts %q, want %q", facts, want)
	}
}

// The ATR is 0.00006, which four decimals round to 0.0001. The distance is 0.00041/0.00006 = 6.83, where the rounded
// ATR gives 4.10. The day high is at 00:51, before the signal window, so the invalidation is 1.1 - 3*0.00006.
func TestImpulseDayDistanceUsesTheUnroundedATR(t *testing.T) {
	bars := flatBars(700, time.Minute, time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC), 1.1, 0.00003, 0.00001)
	bars[150].High = 1.10042
	ev := notifyImpulse(t, testutil.DB(t), "EUR/USD", "M1", bars)
	if want := ", 6.83 ATR below day high, invalidation 1.09982"; !strings.HasSuffix(ev.Message, want) {
		t.Fatalf("message %q, want the suffix %q", ev.Message, want)
	}
}

func TestImpulseLeavesOutFactsWithoutAValue(t *testing.T) {
	last := time.Date(2026, 10, 1, 0, 30, 0, 0, time.UTC)
	flat := func(n int) []marketdata.Candle { return flatBars(n, 5*time.Minute, last, 100, 0.05, 0.04) }
	falling := flat(250)
	shift(falling[:20], 2)
	noRange := flat(199)
	for i := range noRange {
		noRange[i].High, noRange[i].Low, noRange[i].Close = 100, 100, 100
	}
	// The last bar closes above the upper band of 100.3, so the trend flips up. Its wick lifts the middle of the bar to
	// 104.975 and the ATR(10) to 1.095, which puts the lower band at 101.69, above the close of 100.4.
	wick := flat(250)
	shift(wick[:20], 2)
	wick[249].High, wick[249].Close = 110, 100.4
	const vwapOn, dayOn, line = "VWAP +0.35 ATR", "0.10 ATR below day high", "invalidation 99.7"
	for _, c := range []struct {
		name, facts string
		bars        []marketdata.Candle
	}{
		{"200 bars", "bull regime, ADX 0.0, " + vwapOn + ", RSI 100.0, " + dayOn + ", " + line, flat(200)},
		{"199 bars have no regime", "ADX 0.0, " + vwapOn + ", RSI 100.0, " + dayOn + ", " + line, flat(199)},
		{"30 bars", "ADX 0.0, " + vwapOn + ", RSI 100.0, " + dayOn + ", " + line, flat(30)},
		{"29 bars have no ADX, VWAP and RSI", dayOn + ", " + line, flat(29)},
		{"15 bars", dayOn + ", " + line, flat(15)},
		{"14 bars have no day extreme", line, flat(14)},
		{"12 bars", line, flat(12)},
		{"11 bars have no fact", "", flat(11)},
		{"no bar before the UTC day", "bull regime, ADX 0.0, RSI 100.0, " + line,
			flatBars(250, 5*time.Minute, last.Truncate(24*time.Hour).Add(249*5*time.Minute), 100, 0.05, 0.04)},
		{"supertrend against the impulse", "bear regime, ADX 100.0, " + vwapOn + ", RSI 100.0, " + dayOn, falling},
		{"supertrend line above the close after an up flip",
			"bear regime, ADX 100.0, VWAP -1.21 ATR, RSI 100.0, 11.84 ATR below day high", wick},
		// Here the close is beyond both bands. The supertrend checks the upper band first, so its trend is up.
		{"the same wick on a down impulse",
			"bull regime, ADX 100.0, VWAP +1.21 ATR, RSI 0.0, 11.84 ATR above day low", mirror(wick)},
		{"no price range and a line at the close", "RSI 50.0, invalidation 100", noRange},
	} {
		t.Run(c.name, func(t *testing.T) {
			msg := notifyImpulse(t, testutil.DB(t), "WTICO/USD", "M5", c.bars).Message
			_, facts, second := strings.Cut(msg, "\n")
			if facts != c.facts || second != (c.facts != "") {
				t.Fatalf("message %q, want the facts %q", msg, c.facts)
			}
		})
	}
}

// Without the facts read, the transaction rolls back, so neither the signal row nor a delivery stays.
func TestImpulseFailsWhenTheFactsReadFails(t *testing.T) {
	d := testutil.DB(t)
	enablePushover(t, d, true)
	bars := flatBars(20, 5*time.Minute, time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), 100, 0.05, 0.04)
	err := db.Write(t.Context(), d, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`ALTER TABLE candles RENAME TO gone`); err != nil {
			return err
		}
		return sendImpulse(t.Context(), tx, &Notify{Location: time.UTC}, "WTICO/USD", "M5", map[string]any{"impulseVolWindow": 1.0}, bars, false)
	})
	if err == nil || !strings.Contains(err.Error(), "candles") {
		t.Fatalf("error %v, want the failed candle read", err)
	}
	wantRows(t, flipRows(t, d, "WTICO/USD"))
	wantRows(t, outbox(t, d))
}
