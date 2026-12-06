package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// charts records the granularity of every /api/chart request.
type charts struct {
	mu   sync.Mutex
	seen []string
}

func (c *charts) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

// fakeEngine answers every chart with the same bars, the newest completed one opened at 2026-01-01T10:05Z.
func fakeEngine(t *testing.T) (*httptest.Server, *charts) {
	return fakeEngineAt(t, time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC))
}

// fakeEngineAt answers every chart with two completed bars, the newest opened at done, and a forming bar 5 min
// later; the M1 quote is 1.7 and any other timeframe's quote is 2.7.
func fakeEngineAt(t *testing.T, done time.Time) (*httptest.Server, *charts) {
	t.Helper()
	at := func(d time.Duration) string { return done.Add(d).Format(time.RFC3339) }
	prev, next, cur := at(-5*time.Minute), at(5*time.Minute), at(0)
	c := &charts{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/chart", func(w http.ResponseWriter, r *http.Request) {
		gran := r.URL.Query().Get("granularity")
		c.mu.Lock()
		c.seen = append(c.seen, gran)
		c.mu.Unlock()
		last := 2.7
		if gran == "M1" {
			last = 1.7
		}
		// the forming candle moved the quote's line to 999; the series is completed candles only
		fmt.Fprintf(w, `{"candles":[
		  {"time":%[1]q,"open":1,"high":2,"low":1,"close":1.5,"volume":1,"complete":true},
		  {"time":%[2]q,"open":1,"high":2,"low":1,"close":1.6,"volume":1,"complete":true},
		  {"time":%[3]q,"open":1,"high":2,"low":1,"close":1.7,"volume":1,"complete":false}],
		 "supertrend":[{"time":%[1]q,"value":90},{"time":%[2]q,"value":95}],
		 "signals":[{"time":%[1]q,"kind":"supertrend-flip","signal":"sell"},{"time":%[2]q,"kind":"volume-impulse","signal":""}],
		 "quote":{"last":%[4]v,"supertrend":{"value":999}}}`, prev, cur, next, last)
	})
	mux.HandleFunc("/api/indicators", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"indicators":{"atr14":0.42}}`)
	})
	mux.HandleFunc("/api/portfolio", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"portfolio":{"halted":true}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, c
}

func TestFeedReadsOnlyCompletedValues(t *testing.T) {
	srv, seen := fakeEngine(t)
	m, err := EngineFeed{Eng: tools.NewEngine(srv.URL)}.Market(context.Background(), "WTICO/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	if m.Supertrend != 95 {
		t.Fatalf("the trail must follow the line at the last completed candle (95), not the forming quote: %v", m.Supertrend)
	}
	if len(m.Bars) != 2 {
		t.Fatalf("the forming candle must not become a bar: %d", len(m.Bars))
	}
	if m.ATR != 0.42 || !m.Halted || m.Price != 1.7 {
		t.Fatalf("%+v", m)
	}
	if len(m.Flips) != 1 || m.Flips[0].Dir != -1 || len(m.Impulses) != 1 {
		t.Fatalf("flips %v impulses %v", m.Flips, m.Impulses)
	}
	if got := seen.list(); !slices.Equal(got, []string{"M1", "M5"}) {
		t.Fatalf("a nil DB reads M1 from the engine: charts %v", got)
	}
}

func TestCompletedSupertrendIsUnknownWithoutASeries(t *testing.T) {
	if got := completedSupertrend(chartResp{}); got != 0 {
		t.Fatalf("no series means unknown (0), got %v", got)
	}
}

const storeInstrument = "TEST/MONITOR"

// storeFeed stores 3 M1 bars of storeInstrument, the newest opened at least age ago, sets jobOwner.candles to
// owner ("" leaves it unset) and returns a feed on the store with the stored bars.
func storeFeed(t *testing.T, owner string, age time.Duration) (EngineFeed, *charts, []Bar) {
	t.Helper()
	sdb := testutil.DB(t)
	ctx := context.Background()
	if owner != "" {
		if _, _, err := settings.Write(ctx, sdb, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): owner}, nil); err != nil {
			t.Fatal(err)
		}
	}
	newest := time.Now().UTC().Truncate(time.Minute).Add(-age)
	var cs []marketdata.Candle
	var want []Bar
	for i := 2; i >= 0; i-- {
		at, p := newest.Add(-time.Duration(i)*time.Minute), float64(10-i)
		cs = append(cs, marketdata.Candle{Time: at, Open: p, High: p + 1, Low: p - 1, Close: p + 0.5, Volume: 5, Complete: true})
		want = append(want, Bar{Time: at, Open: p, High: p + 1, Low: p - 1, Close: p + 0.5, Volume: 5})
	}
	if _, err := marketdata.Upsert(ctx, sdb, storeInstrument, "M1", cs); err != nil {
		t.Fatal(err)
	}
	srv, seen := fakeEngine(t)
	return EngineFeed{Eng: tools.NewEngine(srv.URL), DB: sdb}, seen, want
}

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

func TestFeedReadsFreshStoreBarsWhenGoOwnsCandles(t *testing.T) {
	f, seen, want := storeFeed(t, "go", time.Minute)
	m, err := f.Market(context.Background(), storeInstrument, "M5")
	if err != nil {
		t.Fatal(err)
	}
	sameBars(t, m.Bars, want)
	if got := seen.list(); !slices.Equal(got, []string{"M5"}) {
		t.Fatalf("fresh store bars need no engine M1 chart: charts %v", got)
	}
	if m.Price != 2.7 || len(m.Flips) != 1 || m.Supertrend != 95 {
		t.Fatalf("price and flips come from the M5 chart: %+v", m)
	}
}

func TestFeedKeepsAnM1PositionsFlipsAndQuoteOnStoreBars(t *testing.T) {
	f, seen, want := storeFeed(t, "go", time.Minute)
	m, err := f.Market(context.Background(), storeInstrument, "M1")
	if err != nil {
		t.Fatal(err)
	}
	sameBars(t, m.Bars, want)
	if got := seen.list(); !slices.Equal(got, []string{"M1"}) {
		t.Fatalf("an M1 position reads the M1 chart once for its flips and quote: charts %v", got)
	}
	if m.Price != 1.7 || len(m.Flips) != 1 {
		t.Fatalf("price and flips come from the M1 chart: %+v", m)
	}
}

// A store that lags the engine by one bar would get the Supertrend line and ATR of a later candle, so the tick
// reads M1 from the engine.
func TestFeedReadsTheEngineWhenTheStoreLagsTheTimeframe(t *testing.T) {
	for _, tc := range []struct {
		granularity string
		charts      []string
	}{
		{"M1", []string{"M1"}},
		{"M5", []string{"M5", "M1"}},
	} {
		t.Run(tc.granularity, func(t *testing.T) {
			f, _, stored := storeFeed(t, "go", time.Minute)
			// the engine completed the bar after the newest stored one
			srv, seen := fakeEngineAt(t, stored[len(stored)-1].Time.Add(time.Minute))
			f.Eng = tools.NewEngine(srv.URL)
			m, err := f.Market(context.Background(), storeInstrument, tc.granularity)
			if err != nil {
				t.Fatal(err)
			}
			if got := seen.list(); !slices.Equal(got, tc.charts) {
				t.Fatalf("charts %v, want %v", got, tc.charts)
			}
			if len(m.Bars) != 2 || m.Bars[1].Close != 1.6 || m.Price != 1.7 || m.Supertrend != 95 {
				t.Fatalf("bars and price come from the engine M1 chart: %+v", m)
			}
		})
	}
}

func TestReachesComparesBarEnds(t *testing.T) {
	var tf chartResp
	if err := json.Unmarshal([]byte(`{"candles":[
	  {"time":"2026-01-01T10:05:00Z","complete":true},{"time":"2026-01-01T10:10:00Z","complete":false}]}`), &tf); err != nil {
		t.Fatal(err)
	}
	bar := func(hhmm string) []Bar {
		at, _ := time.Parse(time.RFC3339, "2026-01-01T"+hhmm+":00Z")
		return []Bar{{Time: at}}
	}
	for _, tc := range []struct {
		newest, granularity string
		want                bool
	}{
		{"10:09", "M5", true},  // both end at 10:10
		{"10:08", "M5", false}, // the M5 line through 10:10 is ahead of a bar that ends at 10:09
		{"10:05", "M1", true},  // equal ends
		{"10:04", "M1", false}, // one bar behind
		{"10:09", "D", false},  // an unknown granularity keeps the engine
	} {
		if got := reaches(bar(tc.newest), tf, tc.granularity); got != tc.want {
			t.Fatalf("newest %s %s: reaches %v, want %v", tc.newest, tc.granularity, got, tc.want)
		}
	}
}

func TestFeedFallsBackToTheEngine(t *testing.T) {
	for _, tc := range []struct {
		name        string
		owner       string
		age         time.Duration
		empty, noDB bool
	}{
		{"stale store", "go", 4 * time.Minute, false, false},
		{"flag unset", "", time.Minute, false, false},
		{"empty store", "go", time.Minute, true, false},
		{"no DB", "go", time.Minute, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen, _ := storeFeed(t, tc.owner, tc.age)
			if tc.noDB {
				f.DB = nil
			}
			if tc.empty {
				if _, err := f.DB.ExecContext(context.Background(), `DELETE FROM candles WHERE instrument = $1`, storeInstrument); err != nil {
					t.Fatal(err)
				}
			}
			m, err := f.Market(context.Background(), storeInstrument, "M5")
			if err != nil {
				t.Fatal(err)
			}
			if got := seen.list(); !slices.Equal(got, []string{"M1", "M5"}) {
				t.Fatalf("charts %v, want the engine M1 path", got)
			}
			if len(m.Bars) != 2 || m.Bars[1].Close != 1.6 || m.Price != 1.7 {
				t.Fatalf("bars and price come from the engine M1 chart: %+v", m)
			}
		})
	}
}

// storeEngine records each request as its path and granularity. Its portfolio is halted, or answers 500 when
// failing is set; its charts carry no candles.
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
		case r.URL.Path == "/api/indicators":
			fmt.Fprint(w, `{"indicators":{"atr14":0.42}}`)
		default:
			fmt.Fprint(w, `{"candles":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return tools.NewEngine(srv.URL), c
}

// goStore returns a feed on an empty store with jobOwner.candles set to owner ("" leaves it unset), a halted engine
// portfolio and a clock that reads now.
func goStore(t *testing.T, owner string, now time.Time) (EngineFeed, *charts) {
	t.Helper()
	sdb := testutil.DB(t)
	if owner != "" {
		if _, _, err := settings.Write(context.Background(), sdb, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): owner}, nil); err != nil {
			t.Fatal(err)
		}
	}
	eng, seen := storeEngine(t, false)
	return EngineFeed{Eng: eng, DB: sdb, Now: func() time.Time { return now }}, seen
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

func TestFeedServesTheMonitorFromTheStore(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second) // the newest M1 and M5 bars closed 20 s ago
	f, seen := goStore(t, "go", now)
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
	if m.Price != m1[len(m1)-1].Close || !m.Halted {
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
	f, _ := goStore(t, "go", now)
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

// The M1 store gate allows 2 bars for an M1 position. The hold-back clock runs 40 s ahead of the real clock, so the
// hold-back has passed while the newest bar, opened 2 min 30 s ago, is inside a 3-bar window but outside 2.
func TestFeedReadsTheEngineForAnM1PositionPastTwoBars(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f, seen := goStore(t, "go", now.Add(40*time.Second))
	put(t, f, "M1", series(150, time.Minute, now.Add(-90*time.Second)))
	if _, err := f.Market(context.Background(), storeInstrument, "M1"); err != nil {
		t.Fatal(err)
	}
	if got := seen.list(); !slices.Contains(got, "/api/chart M1") {
		t.Fatalf("an M1 store past 2 bars takes the engine path: %v", got)
	}
}

func TestFeedServesExactly120TimeframeBarsFromTheStore(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, seen := goStore(t, "go", now)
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
	f, seen := goStore(t, "go", now)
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
	f, seen := goStore(t, "go", now)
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
	f, _ := goStore(t, "go", now)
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
		f, seen := goStore(t, "go", closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-5*time.Minute)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); !errors.Is(err, ErrHeldBack) {
			t.Fatalf("10 s after the close the missing M5 bar must skip the tick: %v", err)
		}
		if got := seen.list(); len(got) != 0 {
			t.Fatalf("a held tick calls no engine path: %v", got)
		}
		// the keeper stored the next M1 bar; 70 s after the close the M5 store still lacks it
		put(t, f, "M1", series(1, time.Minute, closed.Add(time.Minute)))
		f.Now = func() time.Time { return closed.Add(70 * time.Second) }
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
			t.Fatal(err)
		}
		if got := seen.list(); !slices.Equal(got, []string{"/api/chart M5", "/api/indicators M5", "/api/portfolio "}) {
			t.Fatalf("past the hold-back the engine path runs: %v", got)
		}
	})
	t.Run("M1 bar missing", func(t *testing.T) {
		f, seen := goStore(t, "go", closed.Add(10*time.Second))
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
		f, seen := goStore(t, "go", closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-time.Hour)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); !errors.Is(err, ErrHeldBack) {
			t.Fatalf("10 s after the first close after a gap the missing M5 bar must skip the tick: %v", err)
		}
		if got := seen.list(); len(got) != 0 {
			t.Fatalf("a held tick calls no engine path: %v", got)
		}
		// the next M1 bar ends off the M5 grid, so no close is missing and the engine path runs
		put(t, f, "M1", series(1, time.Minute, closed.Add(time.Minute)))
		f.Now = func() time.Time { return closed.Add(70 * time.Second) }
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
			t.Fatal(err)
		}
		if got := seen.list(); len(got) == 0 {
			t.Fatal("past the hold-back the engine path runs")
		}
	})
	t.Run("flag unset", func(t *testing.T) {
		f, seen := goStore(t, "", closed.Add(10*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-5*time.Minute)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
			t.Fatalf("without the go flag there is no hold-back: %v", err)
		}
		if got := seen.list(); !slices.Contains(got, "/api/chart M5") {
			t.Fatalf("without the go flag the engine path runs: %v", got)
		}
	})
	t.Run("exactly 60 s after the close", func(t *testing.T) {
		f, _ := goStore(t, "go", closed.Add(60*time.Second))
		put(t, f, "M1", series(30, time.Minute, closed.Add(time.Minute)))
		put(t, f, "M5", series(150, 5*time.Minute, closed.Add(-5*time.Minute)))
		if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
			t.Fatalf("the hold-back ends at 60 s after the close: %v", err)
		}
	})
}

func TestFeedStoreBranchFallsBackToTheEngine(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name         string
		owner        string
		m1End, tfEnd time.Time
		tfBars       int
		clock        time.Time
	}{
		{"flag unset", "", base.Add(-20 * time.Second), base.Add(-20 * time.Second), 310, base},
		// the M5 bar that closed 70 s ago is missing
		{"timeframe lags", "go", base.Add(-10 * time.Second), base.Add(-70*time.Second - 5*time.Minute), 150, base},
		{"fewer than 120 bars", "go", base.Add(-20 * time.Second), base.Add(-20 * time.Second), 119, base},
		// the M1 store ends a minute before the newest M5 bar, 70 s past that bar's close
		{"M1 ends before the timeframe", "go", base.Add(-70 * time.Second), base.Add(-10 * time.Second), 310, base.Add(60 * time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen := goStore(t, tc.owner, tc.clock)
			put(t, f, "M1", series(30, time.Minute, tc.m1End))
			put(t, f, "M5", series(tc.tfBars, 5*time.Minute, tc.tfEnd))
			if _, err := f.Market(context.Background(), storeInstrument, "M5"); err != nil {
				t.Fatal(err)
			}
			if got := seen.list(); !slices.Contains(got, "/api/chart M5") || !slices.Contains(got, "/api/indicators M5") {
				t.Fatalf("the engine path reads the M5 chart and the indicators: %v", got)
			}
		})
	}
}

func TestFeedStoreBranchFailsWithoutTheKillSwitch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(-20 * time.Second)
	f, _ := goStore(t, "go", now)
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
