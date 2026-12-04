package monitor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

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

// fakeEngine answers every chart with the same bars; the M1 quote is 1.7 and any other timeframe's quote is 2.7.
func fakeEngine(t *testing.T) (*httptest.Server, *charts) {
	t.Helper()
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
		// the forming candle at 10:10 moved the quote's line to 999; the series is completed candles only
		fmt.Fprintf(w, `{"candles":[
		  {"time":"2026-01-01T10:00:00Z","open":1,"high":2,"low":1,"close":1.5,"volume":1,"complete":true},
		  {"time":"2026-01-01T10:05:00Z","open":1,"high":2,"low":1,"close":1.6,"volume":1,"complete":true},
		  {"time":"2026-01-01T10:10:00Z","open":1,"high":2,"low":1,"close":1.7,"volume":1,"complete":false}],
		 "supertrend":[{"time":"2026-01-01T10:00:00Z","value":90},{"time":"2026-01-01T10:05:00Z","value":95}],
		 "signals":[{"time":"2026-01-01T10:00:00Z","kind":"supertrend-flip","signal":"sell"},{"time":"2026-01-01T10:05:00Z","kind":"volume-impulse","signal":""}],
		 "quote":{"last":%v,"supertrend":{"value":999}}}`, last)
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
	ctx := context.Background()
	clean := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM candles WHERE instrument = $1`, storeInstrument); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	t.Cleanup(clean)
	if owner != "" {
		if _, _, err := settings.Write(ctx, pool, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): owner}, nil); err != nil {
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
	return EngineFeed{Eng: tools.NewEngine(srv.URL), Pool: pool}, seen, want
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

func TestFeedFallsBackToTheEngine(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner string
		age   time.Duration
		empty bool
	}{
		{"stale store", "go", 4 * time.Minute, false},
		{"flag unset", "", time.Minute, false},
		{"empty store", "go", time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen, _ := storeFeed(t, tc.owner, tc.age)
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
