package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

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
		t.Fatalf("a nil pool reads M1 from the engine: charts %v", got)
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
	pool := testutil.Pool(t)
	sdb := stdlib.OpenDBFromPool(pool)
	ctx := context.Background()
	clean := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM candles WHERE instrument = $1`, storeInstrument); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	t.Cleanup(clean)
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
	if _, err := marketdata.Upsert(ctx, pool, storeInstrument, "M1", cs); err != nil {
		t.Fatal(err)
	}
	srv, seen := fakeEngine(t)
	return EngineFeed{Eng: tools.NewEngine(srv.URL), Pool: pool, DB: sdb}, seen, want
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
		{"no settings DB", "go", time.Minute, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen, _ := storeFeed(t, tc.owner, tc.age)
			if tc.noDB {
				f.DB = nil
			}
			if tc.empty {
				if _, err := f.Pool.Exec(context.Background(), `DELETE FROM candles WHERE instrument = $1`, storeInstrument); err != nil {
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
