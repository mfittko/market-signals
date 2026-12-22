package monitor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// charts records every engine request.
type charts struct {
	mu   sync.Mutex
	seen []string
}

func (c *charts) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

const storeInstrument = "TEST/MONITOR"

func sameBars(t *testing.T, got, want []Bar) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d bars, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if !g.Time.Equal(w.Time) || g.Open != w.Open || g.High != w.High || g.Low != w.Low || g.Close != w.Close || g.Volume != w.Volume {
			t.Fatalf("bar %d: %+v, want %+v", i, g, w)
		}
	}
}

// storeEngine records each request as its path and granularity. Its portfolio is halted, or answers 500 when
// failing is set; any other path answers no candles.
func storeEngine(t *testing.T, failing bool) (*tools.Engine, *charts) {
	t.Helper()
	c := &charts{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, r.URL.Path+" "+r.URL.Query().Get("granularity"))
		c.mu.Unlock()
		switch {
		case r.URL.Path == "/api/portfolio" && failing:
			http.Error(w, "down", http.StatusInternalServerError)
		case r.URL.Path == "/api/portfolio":
			fmt.Fprint(w, `{"portfolio":{"halted":true}}`)
		default:
			fmt.Fprint(w, `{"candles":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return tools.NewEngine(srv.URL), c
}

// goStore returns a feed on an empty store, a halted engine portfolio and a clock that reads now.
func goStore(t *testing.T, now time.Time) (EngineFeed, *charts) {
	t.Helper()
	eng, seen := storeEngine(t, false)
	return EngineFeed{Eng: eng, DB: testutil.DB(t), Now: func() time.Time { return now }}, seen
}

func put(t *testing.T, f EngineFeed, granularity string, cs []marketdata.Candle) {
	t.Helper()
	if _, err := marketdata.Upsert(context.Background(), f.DB, storeInstrument, granularity, cs); err != nil {
		t.Fatal(err)
	}
}

// series returns n bars of length d, the newest closing at end. Each bar opens at the previous close and closes on
// a sine wave, so the Supertrend flips several times. Volume is 10, with a 2.5x pair at bars 100 and 101 and a 5x
// pair at bars 200 and 201, both on falling bodies.
func series(n int, d time.Duration, end time.Time) []marketdata.Candle {
	cs := make([]marketdata.Candle, n)
	prev := 100.0
	for i := range cs {
		c, v := 100+10*math.Sin(float64(i)/12), 10.0
		switch i {
		case 100, 101:
			v = 25
		case 200, 201:
			v = 50
		}
		cs[i] = marketdata.Candle{Time: end.Add(-time.Duration(n-i) * d), Open: prev, High: max(prev, c) + 0.3, Low: min(prev, c) - 0.3, Close: c, Volume: v, Complete: true}
		prev = c
	}
	return cs
}

func indicatorCandles(cs []marketdata.Candle) []indicator.Candle {
	out := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		out[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}

func wantBars(cs []marketdata.Candle) []Bar {
	out := make([]Bar, len(cs))
	for i, c := range cs {
		out[i] = Bar{Time: c.Time, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}

func sameEvents(t *testing.T, kind string, got, want []Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %v, want %v", kind, got, want)
	}
	for i := range want {
		if !got[i].Time.Equal(want[i].Time) || got[i].Dir != want[i].Dir {
			t.Fatalf("%s %d: %+v, want %+v", kind, i, got[i], want[i])
		}
	}
}

func impulseEvents(cs []indicator.Candle, mult float64) []Event {
	var out []Event
	for _, im := range indicator.Impulses(cs, mult, 20, 10) {
		out = append(out, Event{Time: parseTime(im.Time)})
	}
	return out
}

// wantStale checks a stale market: the newest stored M1 bar, its close as the price, and no engine read.
func wantStale(t *testing.T, m Market, err error, seen *charts, newest []marketdata.Candle) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if !m.Stale || m.Halted || m.Supertrend != 0 || m.ATR != 0 || len(m.Flips)+len(m.Impulses) != 0 {
		t.Fatalf("a stale market carries only the newest stored M1 bar: %+v", m)
	}
	sameBars(t, m.Bars, wantBars(newest))
	if len(newest) > 0 && m.Price != newest[0].Close {
		t.Fatalf("price %v, want the newest stored close %v", m.Price, newest[0].Close)
	}
	if got := seen.list(); len(got) != 0 {
		t.Fatalf("a stale market reads no engine path: %v", got)
	}
}

func TestFeedServesTheMonitorFromTheStore(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second) // the newest M1 and M5 bars closed 20 s ago
	f, seen := goStore(t, now)
	m1, tf := series(30, time.Minute, end), series(310, 5*time.Minute, end)
	put(t, f, "M1", m1)
	put(t, f, "M5", tf)
	m, err := f.Market(context.Background(), storeInstrument, "M5")
	if err != nil {
		t.Fatal(err)
	}
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("the store branch reads only the portfolio from the engine: %v", got)
	}
	sameBars(t, m.Bars, wantBars(m1))
	if m.Stale || m.Price != m1[len(m1)-1].Close || !m.Halted {
		t.Fatalf("price is the newest M1 close and halted comes from the portfolio: %+v", m)
	}
	cs := indicatorCandles(tf)
	if st := indicator.SupertrendSeries(cs[len(cs)-120:]); m.Supertrend != st[len(st)-1].Value {
		t.Fatalf("supertrend %v, want %v over the newest 120 bars", m.Supertrend, st[len(st)-1].Value)
	}
	if atr := indicator.Summary(cs[len(cs)-300:]).ATR14; m.ATR != atr {
		t.Fatalf("atr %v, want %v over the newest 300 bars", m.ATR, atr)
	}
	bars, err := indicator.Supertrend(cs, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	var flips []Event
	for _, fl := range indicator.Flips(cs, bars) {
		dir := 1
		if fl.Signal == "sell" {
			dir = -1
		}
		flips = append(flips, Event{Time: tf[fl.Index].Time, Dir: dir})
	}
	if len(flips) < 2 {
		t.Fatalf("the fixture needs flips: %v", flips)
	}
	sameEvents(t, "flips", m.Flips, flips)
	imps := impulseEvents(cs, 2)
	if len(imps) != 2 {
		t.Fatalf("the fixture needs both volume pairs: %v", imps)
	}
	sameEvents(t, "impulses", m.Impulses, imps)
}

// Bars older than the engine's windows must not move the line or ATR. A steep fall leaves the full series in a
// downtrend, and 10 bars of huge range lift the full ATR; both lie before the newest 300 bars.
func TestFeedWindowsTheLineAndATR(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, _ := goStore(t, now)
	put(t, f, "M1", series(30, time.Minute, end))
	tf := make([]marketdata.Candle, 430)
	prev := 1000.0
	for i := range tf {
		c, spread := 1000-5*float64(i), 0.3 // a steep fall
		if i >= 120 {
			c = 400 + 0.5*float64(i%2*2-1) // flat noise
		}
		if i >= 120 && i < 130 {
			spread = 1e10 // ranges only the full ATR sees
		}
		tf[i] = marketdata.Candle{Time: end.Add(-time.Duration(len(tf)-i) * 5 * time.Minute), Open: prev, High: max(prev, c) + spread, Low: min(prev, c) - spread, Close: c, Volume: 10, Complete: true}
		prev = c
	}
	put(t, f, "M5", tf)
	m, err := f.Market(context.Background(), storeInstrument, "M5")
	if err != nil {
		t.Fatal(err)
	}
	cs := indicatorCandles(tf)
	line := func(cs []indicator.Candle) float64 { st := indicator.SupertrendSeries(cs); return st[len(st)-1].Value }
	if want, full := line(cs[len(cs)-120:]), line(cs); m.Supertrend != want || want == full {
		t.Fatalf("supertrend %v, want %v over the newest 120 bars, distinct from %v over all bars", m.Supertrend, want, full)
	}
	if want, full := indicator.Summary(cs[len(cs)-300:]).ATR14, indicator.Summary(cs).ATR14; m.ATR != want || want == full {
		t.Fatalf("atr %v, want %v over the newest 300 bars, distinct from %v over all bars", m.ATR, want, full)
	}
}

func TestFeedServesExactly120TimeframeBarsFromTheStore(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, seen := goStore(t, now)
	put(t, f, "M1", series(30, time.Minute, end))
	put(t, f, "M5", series(120, 5*time.Minute, end))
	if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
		t.Fatal(err)
	}
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("120 timeframe bars run the store branch: %v", got)
	}
}

func TestFeedServesAnM1PositionFromTheM1Store(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f, seen := goStore(t, now)
	m1 := series(150, time.Minute, now.Add(-20*time.Second))
	put(t, f, "M1", m1)
	m, err := f.Market(context.Background(), storeInstrument, "M1")
	if err != nil {
		t.Fatal(err)
	}
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("an M1 position reads no chart: %v", got)
	}
	sameBars(t, m.Bars, wantBars(m1))
	if len(m.Flips) == 0 || m.Supertrend == 0 || m.ATR == 0 {
		t.Fatalf("the M1 bars carry the line, ATR and flips: %+v", m)
	}
}

func TestFeedReportsAFlipOnTheNewestStoredBar(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, seen := goStore(t, now)
	put(t, f, "M1", series(30, time.Minute, end))
	// a steady rise, then the newest bar closes far below the lower band
	tf := make([]marketdata.Candle, 150)
	for i := range tf {
		c := 100 + float64(i)*0.1
		if i == len(tf)-1 {
			c = 50
		}
		tf[i] = marketdata.Candle{Time: end.Add(-time.Duration(len(tf)-i) * 5 * time.Minute), Open: c - 0.05, High: max(c, c-0.05) + 0.1, Low: c - 0.15, Close: c, Volume: 10, Complete: true}
	}
	put(t, f, "M5", tf)
	m, err := f.Market(context.Background(), storeInstrument, "M5")
	if err != nil {
		t.Fatal(err)
	}
	newest := tf[len(tf)-1].Time
	if len(m.Flips) == 0 || !m.Flips[len(m.Flips)-1].Time.Equal(newest) || m.Flips[len(m.Flips)-1].Dir != -1 {
		t.Fatalf("flips %v, want a sell flip at the newest bar's open %s", m.Flips, newest)
	}
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("the flip needs no engine row: %v", got)
	}
}

func TestFeedImpulseKnobsFollowNode(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, _ := goStore(t, now)
	tf := series(310, 5*time.Minute, end)
	put(t, f, "M1", series(30, time.Minute, end))
	put(t, f, "M5", tf)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, f.DB, settings.FromAPI, map[string]any{"impulseVolMult": 3.0}, nil); err != nil {
		t.Fatal(err)
	}
	cs := indicatorCandles(tf)
	m, err := f.Market(ctx, storeInstrument, "M5")
	if err != nil {
		t.Fatal(err)
	}
	if want := impulseEvents(cs, 3); len(want) != 1 {
		t.Fatalf("a 3x multiplier keeps only the 5x pair: %v", want)
	} else {
		sameEvents(t, "impulses at 3x", m.Impulses, want)
	}
	// the schema refuses 0.5 on write; a raw row falls back to 2
	if _, err := f.DB.ExecContext(ctx, `UPDATE settings SET value = '0.5' WHERE key = 'impulseVolMult'`); err != nil {
		t.Fatal(err)
	}
	if m, err = f.Market(ctx, storeInstrument, "M5"); err != nil {
		t.Fatal(err)
	}
	sameEvents(t, "impulses at the 2x fallback", m.Impulses, impulseEvents(cs, 2))
}

func TestImpulseKnobsFallBackPerKnob(t *testing.T) {
	for _, tc := range []struct {
		name     string
		vals     map[string]any
		mult     float64
		period   int
		cooldown int
	}{
		{"absent", map[string]any{}, 2, 20, 10},
		{"set", map[string]any{"impulseVolMult": 1.5, "impulseVolWindow": 30.0, "impulseCooldownBars": 0.0}, 1.5, 30, 0},
		{"not numbers", map[string]any{"impulseVolMult": "3", "impulseVolWindow": "30", "impulseCooldownBars": true}, 2, 20, 10},
		{"out of range", map[string]any{"impulseVolMult": 0.9, "impulseVolWindow": 0.0, "impulseCooldownBars": -1.0}, 2, 20, 10},
		{"not integers", map[string]any{"impulseVolMult": 2.5, "impulseVolWindow": 20.5, "impulseCooldownBars": 1.5}, 2.5, 20, 10},
		{"huge", map[string]any{"impulseVolWindow": 1e300, "impulseCooldownBars": 1e300}, 2, 1e9, 1e9},
		{"+Inf", map[string]any{"impulseVolWindow": math.Inf(1), "impulseCooldownBars": math.Inf(1)}, 2, 20, 10},
		{"-Inf", map[string]any{"impulseVolWindow": math.Inf(-1), "impulseCooldownBars": math.Inf(-1)}, 2, 20, 10},
	} {
		mult, period, cooldown := impulseKnobs(tc.vals)
		if mult != tc.mult || period != tc.period || cooldown != tc.cooldown {
			t.Fatalf("%s: %v %v %v, want %v %v %v", tc.name, mult, period, cooldown, tc.mult, tc.period, tc.cooldown)
		}
	}
}

// The keeper stores one combo after the other a few seconds past the minute, so one store can hold a close the
// other lacks.
func TestFeedHoldsBackUntilBothStoresHoldTheClose(t *testing.T) {
	closed := time.Now().UTC().Truncate(time.Second).Add(-70 * time.Second) // an M5 close 70 s ago
	t.Run("M5 bar missing", func(t *testing.T) {
		f, seen := goStore(t, closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-5*time.Minute)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); !errors.Is(err, ErrHeldBack) {
			t.Fatalf("10 s after the close the missing M5 bar must skip the tick: %v", err)
		}
		if got := seen.list(); len(got) != 0 {
			t.Fatalf("a held tick calls no engine path: %v", got)
		}
		// the keeper stored the next M1 bar; 70 s after the close the M5 store still lacks it
		next := series(1, time.Minute, closed.Add(time.Minute))
		put(t, f, "M1", next)
		f.Now = func() time.Time { return closed.Add(70 * time.Second) }
		m, err := f.Market(context.Background(), storeInstrument, "M5")
		wantStale(t, m, err, seen, next)
	})
	t.Run("M1 bar missing", func(t *testing.T) {
		f, seen := goStore(t, closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed.Add(-time.Minute)))
		put(t, f, "M5", series(150, 5*time.Minute, closed))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); !errors.Is(err, ErrHeldBack) {
			t.Fatalf("10 s after the close the missing M1 bar must skip the tick: %v", err)
		}
		if got := seen.list(); len(got) != 0 {
			t.Fatalf("a held tick calls no engine path: %v", got)
		}
	})
	t.Run("M5 bar missing after a session gap", func(t *testing.T) {
		// the newest stored M5 bar closed an hour before the first M5 close after the gap
		f, seen := goStore(t, closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-time.Hour)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); !errors.Is(err, ErrHeldBack) {
			t.Fatalf("10 s after the first close after a gap the missing M5 bar must skip the tick: %v", err)
		}
		if got := seen.list(); len(got) != 0 {
			t.Fatalf("a held tick calls no engine path: %v", got)
		}
		// the next M1 bar ends off the M5 grid, so no close is missing and the old M5 store is stale
		next := series(1, time.Minute, closed.Add(time.Minute))
		put(t, f, "M1", next)
		f.Now = func() time.Time { return closed.Add(70 * time.Second) }
		m, err := f.Market(context.Background(), storeInstrument, "M5")
		wantStale(t, m, err, seen, next)
	})
	t.Run("exactly 60 s after the close", func(t *testing.T) {
		f, _ := goStore(t, closed.Add(60*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed.Add(time.Minute)))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-5*time.Minute)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
			t.Fatalf("the hold-back ends at 60 s after the close: %v", err)
		}
	})
}

func TestFeedIsStaleWhenTheStoreGateFails(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name         string
		granularity  string
		m1End, tfEnd time.Time
		m1Bars       int
		tfBars       int
		clock        time.Time
	}{
		// the newest M1 bar opened 5 min ago, past the 3-bar window
		{"old M1 store", "M5", base.Add(-4 * time.Minute), base.Add(-20 * time.Second), 30, 310, base},
		// the M5 bar that closed 70 s ago is missing
		{"timeframe lags", "M5", base.Add(-10 * time.Second), base.Add(-70*time.Second - 5*time.Minute), 30, 150, base},
		{"fewer than 120 bars", "M5", base.Add(-20 * time.Second), base.Add(-20 * time.Second), 30, 119, base},
		{"no timeframe store", "M5", base.Add(-20 * time.Second), base, 30, 0, base},
		// the M1 store ends a minute before the newest M5 bar, 70 s past that bar's close
		{"M1 ends before the timeframe", "M5", base.Add(-70 * time.Second), base.Add(-10 * time.Second), 30, 310, base.Add(60 * time.Second)},
		// the gate allows an M1 position 2 bars; the hold-back clock runs 40 s ahead, so the hold-back has passed
		// while the newest bar, opened 2 min 30 s ago, is inside a 3-bar window but outside 2
		{"M1 position past two bars", "M1", base.Add(-90 * time.Second), time.Time{}, 150, 0, base.Add(40 * time.Second)},
		{"M1 position under 120 bars", "M1", base.Add(-20 * time.Second), time.Time{}, 3, 0, base},
		{"empty store", "M5", time.Time{}, time.Time{}, 0, 0, base},
		{"unknown granularity", "X7", base.Add(-20 * time.Second), time.Time{}, 30, 0, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen := goStore(t, tc.clock)
			m1 := series(tc.m1Bars, time.Minute, tc.m1End)
			if tc.m1Bars > 0 {
				put(t, f, "M1", m1)
			}
			if tc.tfBars > 0 {
				put(t, f, tc.granularity, series(tc.tfBars, 5*time.Minute, tc.tfEnd))
			}
			m, err := f.Market(context.Background(), storeInstrument, tc.granularity)
			wantStale(t, m, err, seen, m1[max(0, len(m1)-1):])
		})
	}
}

func TestFeedNeedsTheCandleStore(t *testing.T) {
	eng, seen := storeEngine(t, false)
	if _, err := (EngineFeed{Eng: eng}).Market(context.Background(), storeInstrument, "M5"); err == nil {
		t.Fatal("a feed without a DB must fail Market")
	}
	if got := seen.list(); len(got) != 0 {
		t.Fatalf("a feed without a DB reads no engine path: %v", got)
	}
}

func TestFeedStoreBranchFailsWithoutTheKillSwitch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, _ := goStore(t, now)
	put(t, f, "M1", series(30, time.Minute, end))
	put(t, f, "M5", series(310, 5*time.Minute, end))
	eng, seen := storeEngine(t, true)
	f.Eng = eng
	if _, err := f.Market(context.Background(), storeInstrument, "M5"); err == nil {
		t.Fatal("a failed portfolio read must fail Market, so no bar is judged without the kill switch")
	}
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("the store branch reads only the portfolio: %v", got)
	}
}

// While Go owns the bot, the kill switch comes from the Go paper account. The engine always answers halted here, so a
// healthy market proves the source. Each failed read is an error, and the next attempt succeeds once it is repaired.
func TestFeedReadsTheKillSwitchFromTheGoAccount(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, seen := goStore(t, now)
	put(t, f, "M1", series(30, time.Minute, end))
	put(t, f, "M5", series(310, 5*time.Minute, end))
	exec := func(q string) {
		t.Helper()
		if _, err := f.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	halted := func(want bool) {
		t.Helper()
		if m, err := f.Market(t.Context(), storeInstrument, "M5"); err != nil || m.Stale || m.Halted != want {
			t.Fatalf("halted %t, want %t: %v", m.Halted, want, err)
		}
	}
	fails := func(want string) {
		t.Helper()
		if _, err := f.Market(t.Context(), storeInstrument, "M5"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("error %v, want %q", err, want)
		}
	}
	owner := func(v string) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), f.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): v}, nil); err != nil {
			t.Fatal(err)
		}
	}

	owner("go")
	fails("paper account not seeded")
	if err := ledger.Seed(t.Context(), f.DB, 1000, now); err != nil {
		t.Fatal(err)
	}
	halted(false)
	if err := ledger.Halt(t.Context(), f.DB, "stop", "test", now); err != nil {
		t.Fatal(err)
	}
	halted(true)
	exec("ALTER TABLE ledger_account RENAME TO away")
	fails("ledger_account")
	exec("ALTER TABLE away RENAME TO ledger_account")
	halted(true)
	exec("ALTER TABLE settings RENAME TO away")
	fails("settings")
	exec("ALTER TABLE away RENAME TO settings")
	halted(true)
	if got := seen.list(); len(got) != 0 {
		t.Fatalf("the engine got requests while Go owns the bot: %v", got)
	}

	if err := ledger.ResetHalt(t.Context(), f.DB, "reset", now); err != nil {
		t.Fatal(err)
	}
	owner("node")
	halted(true)
	if got := seen.list(); !slices.Equal(got, []string{"/api/portfolio "}) {
		t.Fatalf("with node the kill switch comes from the engine: %v", got)
	}
}
