package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// storeEnv is a server on a fresh store with a fake candle provider that counts its requests.
type storeEnv struct {
	st      *queue.Store
	srv     *Server
	hs      *httptest.Server
	upCalls atomic.Int32 // candle provider requests
	windows atomic.Int32 // the requests among them that ask for a whole window
	upFail  atomic.Bool  // the provider answers 500 while set
	upBars  []marketdata.Candle
	upRaw   string                  // when set, the provider sends this body instead of upBars
	upHold  func(instrument string) // when set, the provider runs it before each answer
}

// provider starts the fake candle provider and returns its address.
func (e *storeEnv) provider(t *testing.T) string {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.upCalls.Add(1)
		count := r.URL.Query().Get("count")
		if count == "481" { // 480 complete bars and the forming one
			e.windows.Add(1)
		}
		if e.upHold != nil {
			e.upHold(r.URL.Query().Get("instrument"))
		}
		if e.upFail.Load() || count != "3" && count != "481" {
			http.Error(w, "down", 500)
			return
		}
		if e.upRaw != "" {
			io.WriteString(w, e.upRaw)
			return
		}
		rows := []map[string]any{}
		for _, c := range e.upBars {
			rows = append(rows, map[string]any{"time": c.Time.Format(marketdata.EngineTime), "complete": c.Complete, "volume": c.Volume,
				"mid": map[string]any{"o": fmt.Sprint(c.Open), "h": fmt.Sprint(c.High), "l": fmt.Sprint(c.Low), "c": fmt.Sprint(c.Close)}})
		}
		json.NewEncoder(w).Encode(map[string]any{"candles": rows})
	}))
	t.Cleanup(up.Close)
	return up.URL
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	e := &storeEnv{st: queue.NewDB(testutil.DB(t))}
	url := e.provider(t)
	if _, err := e.st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`); err != nil {
		t.Fatal(err)
	}
	e.srv = New(Config{WorkerToken: "w", IngestToken: "i", Feeds: oandaAt(e.st.DB, url)}, e.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.hs = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.hs.Close)
	return e
}

// closedBars is n complete bars of granularity step around price, the newest opening at newest, oldest first.
func closedBars(price float64, step time.Duration, n int, newest time.Time) []marketdata.Candle {
	var cs []marketdata.Candle
	for i := n - 1; i >= 0; i-- {
		p := price + float64(i%7)/10 + float64(i)/1000
		cs = append(cs, marketdata.Candle{Time: newest.Add(-time.Duration(i) * step), Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i%5), Complete: true})
	}
	return cs
}

// bars stores n WTICO/USD bars of granularity step, the newest opening at newest, and returns them oldest first.
func (e *storeEnv) bars(t *testing.T, gran string, step time.Duration, n int, newest time.Time) []marketdata.Candle {
	t.Helper()
	cs := closedBars(70, step, n, newest)
	if _, err := marketdata.Upsert(context.Background(), e.st.DB, "WTICO/USD", gran, cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

type liveAnswer struct {
	Source     string          `json:"source"`
	Candles    []liveCandle    `json:"candles"`
	Supertrend json.RawMessage `json:"supertrend"`
	Signals    []liveSignal    `json:"signals"`
	Quote      json.RawMessage `json:"quote"`
}

func (e *storeEnv) live(t *testing.T, gran string) liveAnswer {
	t.Helper()
	resp, err := http.Get(e.hs.URL + "/api/v1/instruments/wtico-usd/live?granularity=" + gran)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var a liveAnswer
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != 200 {
		t.Fatalf("live: %d %v", resp.StatusCode, err)
	}
	return a
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func storeSignal(t *testing.T, d *sql.DB, gran string, at time.Time, signal string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD', $1, $2, 'supertrend-flip', $3, 70)`, gran, db.TS(at), signal); err != nil {
		t.Fatal(err)
	}
}

// testNow anchors stored bars at a fixed offset before the real clock, never at a bar slot start, so a slot
// boundary during a test moves neither the store's freshness age nor the day-ago base off their margins.
func testNow() time.Time { return time.Now().UTC().Truncate(time.Second) }

// m5Store stores 300 fresh M5 bars, more than a day, that lack the newest closed bar; the
// provider sends the newest stored bar, the missing one complete and the forming one.
func m5Store(t *testing.T, e *storeEnv) (stored []marketdata.Candle, missing, forming marketdata.Candle) {
	t.Helper()
	now := testNow()
	stored = e.bars(t, "M5", 5*time.Minute, 300, now.Add(-10*time.Minute))
	missing = marketdata.Candle{Time: now.Add(-5 * time.Minute), Open: 70.5, High: 70.9, Low: 70.4, Close: 70.8, Volume: 7, Complete: true}
	forming = marketdata.Candle{Time: now, Open: 70.8, High: 71.2, Low: 70.7, Close: 71.1, Volume: 2}
	e.upBars = []marketdata.Candle{stored[len(stored)-1], missing, forming}
	return
}

func TestLiveAnswersFromTheStoreWithTheMergedAndFormingBars(t *testing.T) {
	e := newStoreEnv(t)
	stored, missing, forming := m5Store(t, e)
	storeSignal(t, e.st.DB, "M5", stored[20].Time, "buy")
	storeSignal(t, e.st.DB, "M5", stored[25].Time, "sell")
	storeSignal(t, e.st.DB, "M5", stored[0].Time.Add(-time.Hour), "sell") // before the first candle
	storeSignal(t, e.st.DB, "H1", stored[22].Time, "sell")                // another timeframe

	a := e.live(t, "M5")
	if a.Source != "store" {
		t.Fatalf("source %q, want the store", a.Source)
	}
	done := append(append([]marketdata.Candle{}, stored...), missing)
	var want []liveCandle
	for _, c := range append(append([]marketdata.Candle{}, done...), forming) {
		want = append(want, liveCandle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume, Complete: c.Complete})
	}
	if !reflect.DeepEqual(a.Candles, want) {
		t.Fatalf("candles: the stored bars, the merged bar and the forming bar last\n got %+v\nwant %+v", a.Candles, want)
	}
	if got, w := string(a.Supertrend), mustJSON(t, indicator.SupertrendSeries(indicatorBars(done))); got != w || len(a.Supertrend) < 10 {
		t.Fatalf("supertrend over the complete bars:\n got %s\nwant %s", got, w)
	}
	// the quote runs over the newest day of stored bars (288 at M5), the merged bar and the forming bar
	q := indicator.Quote(indicatorBars(append(append(append([]marketdata.Candle{}, stored[len(stored)-288:]...), missing), forming)))
	c := marketdata.Change24h(context.Background(), e.st.DB, "WTICO/USD", &forming, time.Now())
	if c == nil || *c == *q.Change24hPct {
		t.Fatalf("the store's day-ago base must differ from the quote's first bar here: %v %v", c, *q.Change24hPct)
	}
	q.Change24hPct = c
	if got, w := string(a.Quote), mustJSON(t, q); got != w {
		t.Fatalf("quote:\n got %s\nwant %s", got, w)
	}
	sigs := []string{}
	for _, g := range a.Signals {
		sigs = append(sigs, g.Granularity+" "+g.Time+" "+g.Signal)
	}
	wantSigs := []string{"M5 " + stored[25].Time.Format(marketdata.EngineTime) + " sell", "M5 " + stored[20].Time.Format(marketdata.EngineTime) + " buy"}
	if !reflect.DeepEqual(sigs, wantSigs) {
		t.Fatalf("signals of the timeframe from the first candle on, newest first, in the engine time form:\n got %v\nwant %v", sigs, wantSigs)
	}
}

func TestLiveStoreCachesTheTailForEightSecondsAndAFailureToo(t *testing.T) {
	e := newStoreEnv(t)
	stored, _, _ := m5Store(t, e)
	clock := time.Now()
	e.srv.tails.now = func() time.Time { return clock }

	e.live(t, "M5")
	clock = clock.Add(8 * time.Second)
	if a := e.live(t, "M5"); e.upCalls.Load() != 1 || len(a.Candles) != len(stored)+2 {
		t.Fatalf("two calls within 8 s make one provider request: %d requests, %d candles", e.upCalls.Load(), len(a.Candles))
	}
	clock = clock.Add(time.Millisecond)
	e.live(t, "M5")
	if e.upCalls.Load() != 2 || e.windows.Load() != 0 {
		t.Fatalf("past 8 s the tail is read again, and never the window: %d requests, %d windows", e.upCalls.Load(), e.windows.Load())
	}

	e.upFail.Store(true)
	clock = clock.Add(9 * time.Second)
	first := e.live(t, "M5")
	clock = clock.Add(5 * time.Second)
	second := e.live(t, "M5")
	if e.upCalls.Load() != 3 {
		t.Fatalf("a failed read is kept for 8 s: %d requests", e.upCalls.Load())
	}
	for _, a := range []liveAnswer{first, second} {
		if a.Source != "store" || len(a.Candles) != len(stored) || a.Candles[len(a.Candles)-1].Time != stored[len(stored)-1].Time.Format(marketdata.EngineTime) {
			t.Fatalf("without a tail the stored bars still answer: %s %d candles", a.Source, len(a.Candles))
		}
	}
}

func TestLiveStoreCancelledCallerStillCachesTheTail(t *testing.T) {
	e := newStoreEnv(t)
	stored, _, _ := m5Store(t, e)
	clock := time.Now()
	e.srv.tails.now = func() time.Time { return clock }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := e.srv.tails.get(ctx, "WTICO/USD", "M5"); len(got) != 3 || e.upCalls.Load() != 1 {
		t.Fatalf("a cancelled caller still reads the provider: %d bars, %d requests", len(got), e.upCalls.Load())
	}
	clock = clock.Add(8 * time.Second)
	if a := e.live(t, "M5"); e.upCalls.Load() != 1 || len(a.Candles) != len(stored)+2 {
		t.Fatalf("the next call within 8 s serves the cached bars: %d requests, %d candles", e.upCalls.Load(), len(a.Candles))
	}
}

func TestLiveStoreClipsTheSupertrendInputToTheWindow(t *testing.T) {
	e := newStoreEnv(t)
	now := testNow()
	stored := e.bars(t, "M5", 5*time.Minute, liveWindow, now.Add(-10*time.Minute))
	missing := marketdata.Candle{Time: now.Add(-5 * time.Minute), Open: 70.5, High: 70.9, Low: 70.4, Close: 70.8, Volume: 7, Complete: true}
	forming := marketdata.Candle{Time: now, Open: 70.8, High: 71.2, Low: 70.7, Close: 71.1, Volume: 2}
	e.upBars = []marketdata.Candle{missing, forming}

	a := e.live(t, "M5")
	n := len(a.Candles)
	if a.Source != "store" || n != liveWindow || a.Candles[0].Time != stored[2].Time.Format(marketdata.EngineTime) || a.Candles[n-1].Complete || a.Candles[n-2].Time != missing.Time.Format(marketdata.EngineTime) {
		t.Fatalf("479 complete candles and the forming one: %s, %d candles, first %s, last %+v", a.Source, n, a.Candles[0].Time, a.Candles[n-1])
	}
	done := append(append([]marketdata.Candle{}, stored[1:]...), missing)
	if got, w := string(a.Supertrend), mustJSON(t, indicator.SupertrendSeries(indicatorBars(done))); got != w {
		t.Fatalf("supertrend over the newest 480 complete bars:\n got %s\nwant %s", got, w)
	}
}

func TestLiveStoreMergesATailThatArrivesNewestFirst(t *testing.T) {
	e := newStoreEnv(t)
	now := testNow()
	stored := e.bars(t, "M5", 5*time.Minute, 30, now.Add(-10*time.Minute))
	// the fake marks the current slot closed, so two closed bars are missing while the store stays fresh
	first := marketdata.Candle{Time: now.Add(-5 * time.Minute), Open: 70.5, High: 70.9, Low: 70.4, Close: 70.8, Volume: 7, Complete: true}
	second := marketdata.Candle{Time: now, Open: 70.8, High: 71.2, Low: 70.7, Close: 71.1, Volume: 2, Complete: true}
	e.upBars = []marketdata.Candle{second, first}

	a := e.live(t, "M5")
	var got []string
	for _, c := range a.Candles[len(a.Candles)-3:] {
		got = append(got, c.Time)
	}
	want := []string{stored[len(stored)-1].Time.Format(marketdata.EngineTime), first.Time.Format(marketdata.EngineTime), second.Time.Format(marketdata.EngineTime)}
	if a.Source != "store" || len(a.Candles) != len(stored)+2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("both missing closed bars are merged, oldest first: %s, %d candles, newest %v", a.Source, len(a.Candles), got)
	}
}

func TestLiveStoreSkipsAFormingBarThatIsNotNewerThanTheStore(t *testing.T) {
	e := newStoreEnv(t)
	stored, _, _ := m5Store(t, e)
	newest := stored[len(stored)-1]
	e.upBars = []marketdata.Candle{{Time: newest.Time, Open: 70.8, High: 71.2, Low: 70.7, Close: 71.1, Volume: 2}}

	a := e.live(t, "M5")
	last := a.Candles[len(a.Candles)-1]
	if a.Source != "store" || len(a.Candles) != len(stored) || last.Time != newest.Time.Format(marketdata.EngineTime) || !last.Complete || last.Close != newest.Close {
		t.Fatalf("the answer ends with the newest stored bar, complete: %s, %d candles, last %+v", a.Source, len(a.Candles), last)
	}
	for _, c := range a.Candles {
		if !c.Complete {
			t.Fatalf("no forming candle: %+v", c)
		}
	}
	// the forming bar is not the quote's newest bar or the change24hPct numerator either
	q := indicator.Quote(indicatorBars(stored[len(stored)-288:]))
	if c := marketdata.Change24h(context.Background(), e.st.DB, "WTICO/USD", nil, time.Now()); c != nil {
		q.Change24hPct = c
	}
	if got, w := string(a.Quote), mustJSON(t, q); got != w {
		t.Fatalf("quote over the stored bars only:\n got %s\nwant %s", got, w)
	}
}

func TestLiveStoreDropsATailBarWithoutAPositivePrice(t *testing.T) {
	for _, tc := range []struct {
		name, close string
		kept        bool
	}{
		{"a price", `"70.9"`, true},
		{"null", `null`, false},
		{"blank", `""`, false},
		{"zero", `"0"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoreEnv(t)
			stored, _, forming := m5Store(t, e)
			e.upRaw = `{"candles":[{"time":"` + forming.Time.Format(marketdata.EngineTime) + `","complete":false,"volume":2,` +
				`"mid":{"o":"70.8","h":"71.2","l":"70.7","c":` + tc.close + `}}]}`

			a := e.live(t, "M5") // fails on an undecodable body
			last := a.Candles[len(a.Candles)-1]
			if tc.kept {
				if a.Source != "store" || len(a.Candles) != len(stored)+1 || last.Complete || last.Close != 70.9 {
					t.Fatalf("a priced forming bar is last: %s, %d candles, last %+v", a.Source, len(a.Candles), last)
				}
				return
			}
			if a.Source != "store" || len(a.Candles) != len(stored) || !last.Complete {
				t.Fatalf("a forming bar with close %s is dropped: %s, %d candles, last %+v", tc.close, a.Source, len(a.Candles), last)
			}
		})
	}
}

func TestLiveStoreReadsANonFiniteTailVolumeAsZero(t *testing.T) {
	for _, tc := range []struct {
		name, volume string
		want         float64
	}{
		{"a string number", `"12"`, 12},
		{"a number", `12`, 12},
		{"not a number", `"abc"`, 0},
		{"out of range", `1e999`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoreEnv(t)
			stored, _, forming := m5Store(t, e)
			e.upRaw = `{"candles":[{"time":"` + forming.Time.Format(marketdata.EngineTime) + `","complete":false,"volume":` + tc.volume + `,` +
				`"mid":{"o":"70.8","h":"71.2","l":"70.7","c":"70.9"}}]}`

			a := e.live(t, "M5") // fails on an undecodable body
			last := a.Candles[len(a.Candles)-1]
			if a.Source != "store" || len(a.Candles) != len(stored)+1 || last.Complete || last.Volume != tc.want {
				t.Fatalf("a forming bar with volume %s is last with volume %v: %s, %d candles, last %+v", tc.volume, tc.want, a.Source, len(a.Candles), last)
			}
		})
	}
}

func TestLiveStoreFreshServerReadsTheTailOnItsFirstCall(t *testing.T) {
	e := newStoreEnv(t)
	m5Store(t, e)
	if a := e.live(t, "M5"); a.Source != "store" || e.upCalls.Load() != 1 {
		t.Fatalf("the first call of a fresh server reads the tail once: %s, %d requests", a.Source, e.upCalls.Load())
	}
	// a replacement server on the same store starts with an empty cache
	e.srv = New(Config{Feeds: e.srv.cfg.Feeds}, e.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.hs = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.hs.Close)
	if a := e.live(t, "M5"); a.Source != "store" || e.upCalls.Load() != 2 {
		t.Fatalf("a new server reads the tail on its first call: %s, %d requests", a.Source, e.upCalls.Load())
	}
}

func TestLiveStoreM1QuoteReadsADayOfBars(t *testing.T) {
	e := newStoreEnv(t)
	now := testNow()
	stored := e.bars(t, "M1", time.Minute, 1500, now.Add(-time.Minute))
	forming := marketdata.Candle{Time: now, Open: 71, High: 71.4, Low: 70.9, Close: 71.2, Volume: 3}
	e.upBars = []marketdata.Candle{forming}
	// the only M5 row is 30 h old, so change24hPct has no base and the quote keeps its own value
	if _, err := marketdata.Upsert(context.Background(), e.st.DB, "WTICO/USD", "M5", []marketdata.Candle{{Time: now.Add(-30 * time.Hour), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	a := e.live(t, "M1")
	want := indicator.Quote(indicatorBars(append(append([]marketdata.Candle{}, stored[len(stored)-1440:]...), forming)))
	window := indicator.Quote(indicatorBars(append(append([]marketdata.Candle{}, stored[len(stored)-liveWindow:]...), forming)))
	if a.Source != "store" || *want.Change24hPct == *window.Change24hPct {
		t.Fatalf("source %s; the day and window quotes must differ: %v %v", a.Source, *want.Change24hPct, *window.Change24hPct)
	}
	// the window holds 480 candles: 479 stored and the forming one
	n := len(a.Candles)
	if n != liveWindow || a.Candles[0].Time != stored[len(stored)-liveWindow+1].Time.Format(marketdata.EngineTime) || a.Candles[n-1].Complete || a.Candles[n-2].Time != stored[len(stored)-1].Time.Format(marketdata.EngineTime) {
		t.Fatalf("%d candles, first %s, last %+v", n, a.Candles[0].Time, a.Candles[n-1])
	}
	if got, w := string(a.Quote), mustJSON(t, want); got != w {
		t.Fatalf("the M1 quote runs over 1440 bars:\n got %s\nwant %s", got, w)
	}
}

// wantStale checks the stale-store answer for WTICO/USD at gran.
func wantStale(t *testing.T, what string, code int, out map[string]any, gran string) {
	t.Helper()
	if code != http.StatusServiceUnavailable || out["error"] != "the candle store is stale for WTICO/USD "+gran || out["hint"] != "check the keeper in health" {
		t.Fatalf("%s: %d %v, want the stale-store error", what, code, out)
	}
}

func TestLiveAsksNoProviderForAnUnknownTimeframe(t *testing.T) {
	e := newStoreEnv(t)
	for _, gran := range []string{"D", "W", "X7"} { // timeframes without a bar length
		for _, tile := range []string{"", "&tile=1"} {
			code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/wtico-usd/live?granularity="+gran+tile, "", "", nil)
			wantStale(t, "live "+gran+tile, code, out, gran)
		}
	}
	if e.upCalls.Load() != 0 {
		t.Fatalf("the provider got %d requests", e.upCalls.Load())
	}
}

func TestLiveReadsNoWindowForAKeptPair(t *testing.T) {
	e := newStoreEnv(t)
	clock := time.Now()
	e.srv.tails.now = func() time.Time { return clock }
	e.bars(t, "H1", time.Hour, 30, testNow().Add(-time.Hour))
	for i, q := range []string{"H1", "H1&tile=1", "H1&tile=1", "H1"} {
		if a := e.live(t, q); a.Source != "store" || len(a.Candles) != 30 {
			t.Fatalf("%s of a kept pair answers from the store: %s, %d candles", q, a.Source, len(a.Candles))
		}
		// the page and the tile share the tail for 8 s, and the jump after the second request ends that time
		if want := int32(i/2 + 1); e.upCalls.Load() != want || e.windows.Load() != 0 {
			t.Fatalf("request %d: %d provider requests, want %d; %d windows, want 0", i, e.upCalls.Load(), want, e.windows.Load())
		}
		if i == 1 {
			clock = clock.Add(9 * time.Second)
		}
	}
}

// tileStart is a fixed time at the start of a bar of each timeframe.
var tileStart = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// newTileEnv is the window cache of a server without a store. The returned clock starts at tileStart plus offset.
func newTileEnv(t *testing.T, offset time.Duration) (*storeEnv, *tailCache, *time.Time) {
	t.Helper()
	e, clock := &storeEnv{}, tileStart.Add(offset)
	e.srv = New(Config{Feeds: oandaAt(nil, e.provider(t))}, queue.NewDB(nil), slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.srv.windows.now = func() time.Time { return clock }
	e.upBars = closedBars(90, time.Minute, 20, tileStart.Add(-time.Hour))
	return e, &e.srv.windows, &clock
}

func TestTileReadsTheProviderOncePerBarAndAtLeastEveryFiveMinutes(t *testing.T) {
	const second = time.Second
	five := map[time.Duration]int32{3 * second: 1, 4 * second: 1, 5 * second: 2, 65 * second: 2, 299 * second: 2, 304 * second: 2, 305 * second: 3, 604 * second: 3, 605 * second: 4}
	for _, tc := range []struct {
		name, gran string
		reads      map[time.Duration]int32 // the provider reads after a request at this time past 12:00
	}{
		{"M1", "M1", map[time.Duration]int32{3 * second: 1, 4 * second: 1, 5 * second: 2, 64 * second: 2, 65 * second: 3, 124 * second: 3, 125 * second: 4}},
		{"M5", "M5", five},
		{"H4", "H4", five},
		{"M5 from the end of a bar", "M5", map[time.Duration]int32{299 * second: 1, 304 * second: 1, 305 * second: 2}},
		{"H4 from the end of five minutes", "H4", map[time.Duration]int32{299 * second: 1, 304 * second: 1, 305 * second: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, c, clock := newTileEnv(t, 0)
			var times []time.Duration
			for at := range tc.reads {
				times = append(times, at)
			}
			slices.Sort(times)
			for _, at := range times {
				*clock = tileStart.Add(at)
				if bars := c.getTile(t.Context(), "WTICO/USD", tc.gran); len(bars) != 20 || e.windows.Load() != tc.reads[at] {
					t.Fatalf("%s past 12:00: %d bars, %d reads, want %d", at, len(bars), e.windows.Load(), tc.reads[at])
				}
			}
		})
	}
}

func TestTileReadsAgainAfterAReadThatABarEndCrosses(t *testing.T) {
	for _, gran := range []string{"M1", "M5", "H4"} {
		e, c, clock := newTileEnv(t, 303*time.Second)
		e.upHold = func(string) { *clock = clock.Add(3 * time.Second) } // the first read runs from 12:05:03 to 12:05:06
		c.getTile(t.Context(), "WTICO/USD", gran)
		e.upHold = nil
		for i := range 2 {
			if c.getTile(t.Context(), "WTICO/USD", gran); e.windows.Load() != 2 {
				t.Fatalf("%s request %d after the read: %d reads, want 2", gran, i, e.windows.Load())
			}
		}
	}
}

func TestTileShowsALateBarAfterTheNextStep(t *testing.T) {
	for gran, step := range map[string]time.Duration{"M1": time.Minute, "H4": 5 * time.Minute} {
		e, c, clock := newTileEnv(t, step+5*time.Second)
		bars := e.upBars
		c.getTile(t.Context(), "WTICO/USD", gran) // the provider does not have the bar yet
		e.upBars = append(slices.Clone(bars), closedBars(91, time.Minute, 1, tileStart)...)
		*clock = tileStart.Add(2*step + 4*time.Second)
		if got := c.getTile(t.Context(), "WTICO/USD", gran); len(got) != 20 {
			t.Fatalf("%s before the next step: %d bars, want 20", gran, len(got))
		}
		*clock = clock.Add(time.Second)
		if got := c.getTile(t.Context(), "WTICO/USD", gran); len(got) != 21 || e.windows.Load() != 2 {
			t.Fatalf("%s after the next step: %d bars, %d reads, want 21 and 2", gran, len(got), e.windows.Load())
		}
	}
}

func TestTileOfAClosedMarketCostsOneReadPerStep(t *testing.T) {
	for _, tc := range []struct {
		gran  string
		bars  int // 0 is an empty answer of the provider
		reads int32
	}{{"M1", 20, 20}, {"M1", 0, 20}, {"H4", 20, 4}, {"H4", 0, 4}} {
		e, c, clock := newTileEnv(t, 5*time.Second)
		e.upBars = e.upBars[:tc.bars]
		for range 40 { // 20 minutes of polls
			if got := c.getTile(t.Context(), "WTICO/USD", tc.gran); len(got) != tc.bars {
				t.Fatalf("%s: %d bars, want %d", tc.gran, len(got), tc.bars)
			}
			*clock = clock.Add(30 * time.Second)
		}
		if e.windows.Load() != tc.reads {
			t.Fatalf("%s with %d bars: %d reads in 20 minutes, want %d", tc.gran, tc.bars, e.windows.Load(), tc.reads)
		}
	}
}

func TestTileReadsOncePerTwoMinutesInAnOutage(t *testing.T) {
	for _, gran := range []string{"M1", "M5", "H4"} {
		e, c, clock := newTileEnv(t, 0)
		e.upFail.Store(true)
		for i := range 8 { // 4 minutes of polls
			if got := c.getTile(t.Context(), "WTICO/USD", gran); got != nil || e.windows.Load() != int32(i/4+1) {
				t.Fatalf("%s poll %d: %d bars, %d reads, want none and %d", gran, i, len(got), e.windows.Load(), i/4+1)
			}
			*clock = clock.Add(30 * time.Second)
		}
		e.upFail.Store(false)
		if got := c.getTile(t.Context(), "WTICO/USD", gran); len(got) != 20 || e.windows.Load() != 3 {
			t.Fatalf("%s after the outage: %d bars, %d reads, want 20 and 3", gran, len(got), e.windows.Load())
		}
	}
}

func TestTilesReadAtMostFourWindowsAtTheSameTime(t *testing.T) {
	e, c, _ := newTileEnv(t, 0)
	var open, most atomic.Int32
	arrived, release := make(chan struct{}, 18), make(chan struct{})
	e.upHold = func(string) {
		n := open.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		arrived <- struct{}{}
		<-release
		open.Add(-1)
	}
	var loaded atomic.Int32
	var wg sync.WaitGroup
	for i := range 18 {
		wg.Go(func() {
			if len(c.getTile(t.Context(), fmt.Sprintf("T%d/USD", i), "M5")) == 20 {
				loaded.Add(1)
			}
		})
	}
	for range 4 {
		<-arrived
	}
	select {
	case <-arrived:
		t.Error("a fifth read started while four were open")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if most.Load() != 4 || loaded.Load() != 18 || e.windows.Load() != 18 {
		t.Fatalf("%d open reads at most, %d tiles loaded, %d reads; want 4, 18 and 18", most.Load(), loaded.Load(), e.windows.Load())
	}
}

func TestMarketPageReadsWhileTheTilesWait(t *testing.T) {
	e, c, _ := newTileEnv(t, 0)
	arrived, release := make(chan struct{}, 4), make(chan struct{})
	e.upHold = func(instrument string) {
		if strings.HasPrefix(instrument, "T") {
			arrived <- struct{}{}
			<-release
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	free := sync.OnceFunc(func() { close(release) })
	defer free() // before the Wait, also after a failure
	for i := range 4 {
		wg.Go(func() { c.getTile(t.Context(), fmt.Sprintf("T%d/USD", i), "M5") })
	}
	for range 4 {
		<-arrived
	}
	waiting := make(chan int, 2)
	for _, instrument := range []string{"XAU/USD", "XAG/USD"} {
		wg.Go(func() { waiting <- len(c.getTile(t.Context(), instrument, "M5")) })
	}
	time.Sleep(50 * time.Millisecond)                           // lets both tiles reach their wait; a slower start weakens the check and fails nothing
	for _, instrument := range []string{"XAU/USD", "BCO/USD"} { // with and without a waiting tile
		page := make(chan int, 1)
		go func() { page <- len(c.get(t.Context(), instrument, "M5")) }()
		select {
		case n := <-page:
			if n != 20 {
				t.Fatalf("the page of %s has %d bars, want 20", instrument, n)
			}
		case <-time.After(3 * time.Second): // below the 5 s after which a held tile read ends
			t.Fatalf("the page of %s waits for the tiles", instrument)
		}
	}
	free()
	// the tile of XAU/USD uses the bars of the page, so only the tile of XAG/USD reads
	if a, b := <-waiting, <-waiting; a != 20 || b != 20 || e.windows.Load() != 7 {
		t.Fatalf("the waiting tiles have %d and %d bars after %d reads, want 20, 20 and 7", a, b, e.windows.Load())
	}
}

func TestTileWithoutAPlaceStoresNothing(t *testing.T) {
	e := newStoreEnv(t)
	e.upBars = closedBars(90, 5*time.Minute, 20, testNow().Add(-5*time.Minute))
	c := &e.srv.windows
	c.wait = time.Millisecond
	for range cap(c.places) {
		c.places <- struct{}{}
	}
	code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/wtico-usd/live?granularity=M5&tile=1", "", "", nil)
	if code != http.StatusServiceUnavailable || out["error"] != "the candles of WTICO/USD M5 could not be loaded" || e.upCalls.Load() != 0 {
		t.Fatalf("a tile without a place: %d %v, %d requests", code, out, e.upCalls.Load())
	}
	<-c.places
	c.wait = tileWait
	if a := e.live(t, "M5&tile=1"); a.Source != "provider" || len(a.Candles) != 20 || e.windows.Load() != 1 {
		t.Fatalf("the next tile request reads the provider: %s, %d candles, %d reads", a.Source, len(a.Candles), e.windows.Load())
	}
	if len(c.places) != cap(c.places)-1 {
		t.Fatalf("the tile keeps its place: %d taken", len(c.places))
	}
}

func TestTileAndMarketPageShareTheWindow(t *testing.T) {
	e := newStoreEnv(t)
	clock := tileStart.Add(5 * time.Second)
	e.srv.windows.now = func() time.Time { return clock }
	e.upBars = closedBars(90, 5*time.Minute, 20, testNow().Add(-5*time.Minute))
	for _, q := range []struct {
		what, query    string
		wait           time.Duration
		reads, candles int
	}{
		{"the first tile", "M5&tile=1", 0, 1, 20},
		{"a page within 8 s", "M5", 8 * time.Second, 1, 20},
		{"a tile after 8 s", "M5&tile=1", time.Second, 1, 20},
		{"a page after 8 s", "M5", 0, 2, 21},
		{"a tile after the page", "M5&tile=1", 30 * time.Second, 2, 21},
	} {
		clock = clock.Add(q.wait)
		if a := e.live(t, q.query); a.Source != "provider" || len(a.Candles) != q.candles || int(e.windows.Load()) != q.reads {
			t.Fatalf("%s: %s, %d candles, %d reads; want %d and %d", q.what, a.Source, len(a.Candles), e.windows.Load(), q.candles, q.reads)
		}
		e.upBars = closedBars(90, 5*time.Minute, 21, testNow().Add(-5*time.Minute))
	}
}

func TestTileOfEachMarketShowsCandlesAndAddsNoPair(t *testing.T) {
	e := newStoreEnv(t)
	b, err := os.ReadFile("../../../config/candle-symbols.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Markets map[string][]struct{ Symbol, Name string }
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	store := marketdata.PGStore{DB: e.st.DB}
	pairs, err := store.Pairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before := rows(t, e.st.DB, "candles")
	e.upBars = closedBars(90, 5*time.Minute, 20, testNow().Add(-5*time.Minute))
	asked := 0
	for market, list := range f.Markets {
		for _, m := range list {
			if _, err := e.st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, m.Symbol, m.Name, market); err != nil {
				t.Fatal(err)
			}
			slug := strings.ReplaceAll(strings.ToLower(m.Symbol), "/", "-")
			code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/"+slug+"/live?granularity=M5&tile=1", "", "", nil)
			if candles, _ := out["candles"].([]any); code != 200 || out["source"] != "provider" || len(candles) != 20 {
				t.Errorf("the tile of %s: %d %v with %d candles", m.Symbol, code, out["source"], len(candles))
			}
			asked++
		}
	}
	if asked == 0 {
		t.Fatal("the instrument list is empty")
	}
	after, err := store.Pairs(t.Context())
	if err != nil || !reflect.DeepEqual(after, pairs) || !reflect.DeepEqual(rows(t, e.st.DB, "candles"), before) {
		t.Fatalf("a tile changes what the keeper sweeps: %v, before %v (%v)", after, pairs, err)
	}
}

func TestLiveLoadsTheWindowOfAPairWithoutFreshBars(t *testing.T) {
	for _, tc := range []struct {
		name, gran string
		step       time.Duration
		stored     int
	}{
		{"no stored bar", "M15", 15 * time.Minute, 0},
		{"old stored bars", "M5", 5 * time.Minute, 30},
		{"a day of old stored M1 bars", "M1", time.Minute, 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoreEnv(t)
			now := testNow()
			if tc.stored > 0 {
				e.bars(t, tc.gran, tc.step, tc.stored, now.Add(-4*tc.step))
			}
			done := closedBars(90, tc.step, liveWindow, now.Add(-tc.step))
			forming := marketdata.Candle{Time: now, Open: 90.8, High: 91.2, Low: 90.7, Close: 91.1, Volume: 2}
			e.upBars = append([]marketdata.Candle{forming}, done...)
			slices.Reverse(e.upBars[1:]) // the provider answers newest first

			a := e.live(t, tc.gran)
			n := len(a.Candles)
			if a.Source != "provider" || n != liveWindow || a.Candles[0].Time != done[1].Time.Format(marketdata.EngineTime) ||
				a.Candles[n-1].Complete || a.Candles[n-1].Close != forming.Close || a.Candles[n-2].Time != done[len(done)-1].Time.Format(marketdata.EngineTime) {
				t.Fatalf("479 complete provider bars and the forming one: %s, %d candles, first %+v, last %+v", a.Source, n, a.Candles[0], a.Candles[n-1])
			}
			if got, w := string(a.Supertrend), mustJSON(t, indicator.SupertrendSeries(indicatorBars(done))); got != w {
				t.Fatalf("supertrend over the provider bars:\n got %s\nwant %s", got, w)
			}
			day := min(liveWindow, int(24*time.Hour/tc.step))
			q := indicator.Quote(indicatorBars(append(slices.Clone(done[liveWindow-day:]), forming)))
			if c := marketdata.Change24h(context.Background(), e.st.DB, "WTICO/USD", &forming, time.Now()); c != nil {
				q.Change24hPct = c
			}
			if got, w := string(a.Quote), mustJSON(t, q); got != w {
				t.Fatalf("quote over the provider bars:\n got %s\nwant %s", got, w)
			}
		})
	}
}

func TestLiveChange24hUsesTheNewestProviderBarWithoutAFormingBar(t *testing.T) {
	e := newStoreEnv(t)
	now := testNow()
	stored := e.bars(t, "M5", 5*time.Minute, 30, now.Add(-2*time.Hour))
	e.upBars = closedBars(90, 5*time.Minute, 20, now.Add(-5*time.Minute))

	a := e.live(t, "M5")
	var q struct{ Last, Change24hPct float64 }
	if err := json.Unmarshal(a.Quote, &q); err != nil {
		t.Fatal(err)
	}
	// the oldest stored bar is the nearest to a day ago
	last, base := e.upBars[len(e.upBars)-1].Close, stored[0].Close
	if want := indicator.ToFixed((last-base)/base*100, 2); a.Source != "provider" || q.Last != last || q.Change24hPct != want {
		t.Fatalf("%s: last %v, change %v; want the provider close %v and its change %v", a.Source, q.Last, q.Change24hPct, last, want)
	}
}

func TestLiveReadsOneWindowForSeveralPagesAndKeepsNoPair(t *testing.T) {
	e := newStoreEnv(t)
	clock := time.Now()
	e.srv.windows.now = func() time.Time { return clock }
	e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(-time.Hour))
	store := marketdata.PGStore{DB: e.st.DB}
	pairs, err := store.Pairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before := rows(t, e.st.DB, "candles")
	e.upBars = closedBars(90, 15*time.Minute, 20, testNow().Add(-15*time.Minute))

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { _, _ = e.srv.liveFromStore(t.Context(), "WTICO/USD", "M15", false) })
	}
	wg.Wait()
	clock = clock.Add(8 * time.Second)
	if a := e.live(t, "M15"); e.upCalls.Load() != 1 || e.windows.Load() != 1 || len(a.Candles) != 20 {
		t.Fatalf("the pages share one window within 8 s: %d requests, %d windows, %d candles", e.upCalls.Load(), e.windows.Load(), len(a.Candles))
	}
	clock = clock.Add(time.Millisecond)
	if e.live(t, "M15"); e.windows.Load() != 2 {
		t.Fatalf("past 8 s the window is read again: %d windows", e.windows.Load())
	}
	after, err := store.Pairs(t.Context())
	if err != nil || !reflect.DeepEqual(after, pairs) || !reflect.DeepEqual(rows(t, e.st.DB, "candles"), before) {
		t.Fatalf("an opened page changes what the keeper sweeps: %v, before %v (%v)", after, pairs, err)
	}

	// the keeper stores the pair once somebody watches it, and the page reads the store again
	e.bars(t, "M15", 15*time.Minute, 30, testNow().Add(-15*time.Minute))
	if a := e.live(t, "M15"); a.Source != "store" || e.windows.Load() != 2 {
		t.Fatalf("a kept pair answers from the store: %s, %d windows", a.Source, e.windows.Load())
	}
}

func TestLiveNamesAFailedLoadAndTriesAgain(t *testing.T) {
	e := newStoreEnv(t)
	clock := time.Now()
	e.srv.windows.now = func() time.Time { return clock }
	e.upBars = closedBars(90, 5*time.Minute, 20, testNow().Add(-5*time.Minute))
	e.upFail.Store(true)
	feed := &marketdata.FeedHealth{}
	e.srv.cfg.FeedHealth = feed
	for _, tc := range []struct {
		name string
		snap *marketdata.FeedSnapshot
		hint any
	}{
		{"no sweep", nil, nil},
		{"another pair fails", &marketdata.FeedSnapshot{Failing: []string{"WTICO/USD|M1"}, Stale: []string{"XAU/USD|M5"}}, nil},
		{"the pair fails", &marketdata.FeedSnapshot{Failing: []string{"WTICO/USD|M5"}}, "check the keeper in health"},
		{"the pair is stale", &marketdata.FeedSnapshot{Stale: []string{"WTICO/USD|M5"}}, "check the keeper in health"},
		{"the price basis of the pair has changed", &marketdata.FeedSnapshot{Changed: []string{"WTICO/USD|M5"}}, "check the keeper in health"},
	} {
		if tc.snap != nil {
			feed.Store(*tc.snap)
		}
		code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/wtico-usd/live?granularity=M5", "", "", nil)
		if code != http.StatusServiceUnavailable || out["error"] != "the candles of WTICO/USD M5 could not be loaded" || out["hint"] != tc.hint {
			t.Errorf("%s: %d %v, want the hint %v", tc.name, code, out, tc.hint)
		}
	}
	if e.upCalls.Load() != 1 {
		t.Fatalf("a failed read is kept for 8 s: %d requests", e.upCalls.Load())
	}
	e.upFail.Store(false)
	clock = clock.Add(9 * time.Second)
	if a := e.live(t, "M5"); a.Source != "provider" || len(a.Candles) != 20 || e.upCalls.Load() != 2 {
		t.Fatalf("a later request reads the provider again: %s, %d candles, %d requests", a.Source, len(a.Candles), e.upCalls.Load())
	}
}

func TestLiveCleansTheWindowOfTheProvider(t *testing.T) {
	now := testNow()
	row := func(ago int, price, volume string, complete bool) string {
		return fmt.Sprintf(`{"time":%q,"complete":%t,"volume":%s,"mid":{"o":"70","h":"71","l":"69","c":%s}}`,
			now.Add(-time.Duration(ago)*5*time.Minute).Format(marketdata.EngineTime), complete, volume, price)
	}
	for _, tc := range []struct {
		name string
		rows []string
		want []float64 // the volumes of the candles; nil when the window is not loaded
	}{
		{"empty answer", nil, nil},
		{"only a forming bar", []string{row(0, `"70"`, "1", false)}, nil},
		{"no positive price", []string{row(2, `"0"`, "1", true), row(1, "null", "1", true)}, nil},
		{"one bar", []string{row(1, `"70"`, "4", true)}, []float64{4}},
		{"unsorted, zero prices and broken volumes", []string{row(0, `"70"`, "1e999", false), row(1, `"70"`, `"abc"`, true),
			row(2, `"0"`, "7", true), row(4, `"70"`, "5", true), row(3, `"70"`, "6", true)}, []float64{5, 6, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoreEnv(t)
			e.upRaw = `{"candles":[` + strings.Join(tc.rows, ",") + `]}`
			if tc.want == nil {
				code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/wtico-usd/live?granularity=M5", "", "", nil)
				if code != http.StatusServiceUnavailable || out["error"] != "the candles of WTICO/USD M5 could not be loaded" {
					t.Fatalf("%d %v, want not loaded", code, out)
				}
				return
			}
			a := e.live(t, "M5")
			var got []float64
			for i, c := range a.Candles {
				got = append(got, c.Volume)
				if i > 0 && c.Time <= a.Candles[i-1].Time {
					t.Errorf("the candles are not in time order: %+v", a.Candles)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("volumes %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLiveAnswersFromAFreshStoreWithTheCandleFlagUnset(t *testing.T) {
	e := newStoreEnv(t)
	e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(-5*time.Minute))
	if a := e.live(t, "M5"); a.Source != "store" || len(a.Candles) != 30 {
		t.Fatalf("the store answers whatever the flag: %s, %d candles", a.Source, len(a.Candles))
	}
}

// candleAgent registers the mock agent a1 on WTICO/USD M5.
func (e *storeEnv) candleAgent(t *testing.T) {
	t.Helper()
	if err := e.st.UpsertAgent(context.Background(), queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

func TestRunChartAnswersStaleWithoutAFreshStore(t *testing.T) {
	e := newStoreEnv(t)
	e.candleAgent(t)
	e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(-time.Hour))
	a, err := e.st.Ingest(context.Background(), queue.IngestInput{IdemKey: "s1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo",
		Payload: json.RawMessage(`{"close":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	code, out := call(t, "GET", e.hs.URL+"/api/v1/runs/"+jn(float64(a.Runs[0].RunID))+"/chart", "", "", nil)
	wantStale(t, "run chart", code, out, "M5")
}

func TestOperatorRunAnswersStaleWithoutAFreshStore(t *testing.T) {
	for name, newest := range map[string]time.Duration{"old store": -time.Hour, "fresh store under 120 bars": -5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			e := newStoreEnv(t)
			e.candleAgent(t)
			e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(newest))
			code, out := call(t, "POST", e.hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"engine"}`, nil)
			wantStale(t, "operator run", code, out, "M5")
		})
	}
}

func TestChartCandlesReadsTheStore(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t)
	now := testNow()
	stored := e.bars(t, "M5", 5*time.Minute, 70, now.Add(-5*time.Minute))

	if _, _, _, err := chartCandles(ctx, e.st.DB, "WTICO/USD", "M15", json.RawMessage(`{}`)); !errors.Is(err, marketdata.ErrStale) {
		t.Fatalf("a pair without stored bars answers stale: %v", err)
	}
	asOf := `{"asOf":"` + stored[65].Time.Format(marketdata.EngineTime) + `"}`
	c, src, _, err := chartCandles(ctx, e.st.DB, "WTICO/USD", "M5", json.RawMessage(asOf))
	if err != nil || src != "store" || len(c) != 60 {
		t.Fatalf("the newest 60 stored bars: %v %s %d", err, src, len(c))
	}
	if c[0].Time != stored[10].Time.Format(marketdata.EngineTime) || c[59].Close != stored[69].Close {
		t.Fatalf("the window runs from the 60th newest bar to the newest: %+v %+v", c[0], c[59])
	}
	outside := `{"asOf":"` + stored[5].Time.Format(marketdata.EngineTime) + `"}`
	c, src, reason, err := chartCandles(ctx, e.st.DB, "WTICO/USD", "M5", json.RawMessage(outside))
	if err != nil || src != "none" || len(c) != 0 || !strings.Contains(reason, "current candle window") {
		t.Fatalf("an asOf outside the stored window answers none: %v %s %d %q", err, src, len(c), reason)
	}
}

func TestChartCandlesAnswerWhileTheKeeperStoresTheNewestClosedBar(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		newest time.Duration
		fresh  bool
	}{"opened 2 to 3 bars ago": {-10 * time.Minute, true}, "opened 3 bars ago": {-15 * time.Minute, false}} {
		t.Run(name, func(t *testing.T) {
			e := newStoreEnv(t)
			stored := e.bars(t, "M5", 5*time.Minute, 60, testNow().Add(c.newest))
			got, src, _, err := chartCandles(ctx, e.st.DB, "WTICO/USD", "M5", json.RawMessage(`{}`))
			if c.fresh && (err != nil || src != "store" || len(got) != 60 || got[59].Time != stored[59].Time.Format(marketdata.EngineTime)) {
				t.Fatalf("a store one bar behind still answers: %v %s %d", err, src, len(got))
			}
			if !c.fresh && !errors.Is(err, marketdata.ErrStale) {
				t.Fatalf("a store more than one bar behind answers stale: %v", err)
			}
		})
	}
}

// rows lists every row of a table as text, in key order.
func rows(t *testing.T, d *sql.DB, table string) []string {
	t.Helper()
	rs, err := d.Query(`SELECT * FROM ` + table + ` ORDER BY 1, 2, 3`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	var out []string
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(vals...))
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLiveAndRunChartOnTheStoreWriteNothing(t *testing.T) {
	e := newStoreEnv(t)
	// the run chart owns the store at 2 bars, so the newest closed bar is stored here
	now := testNow()
	stored := e.bars(t, "M5", 5*time.Minute, 30, now.Add(-5*time.Minute))
	e.upBars = []marketdata.Candle{{Time: now, Open: 70.8, High: 71.2, Low: 70.7, Close: 71.1, Volume: 2}}
	storeSignal(t, e.st.DB, "M5", stored[20].Time, "buy")
	if err := e.st.UpsertAgent(context.Background(), queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a, err := e.st.Ingest(context.Background(), queue.IngestInput{IdemKey: "w1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo",
		Payload: json.RawMessage(`{"close":1,"asOf":"` + stored[25].Time.Format(marketdata.EngineTime) + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{"candles", "signals", "settings"}
	before := map[string][]string{}
	for _, tb := range tables {
		before[tb] = rows(t, e.st.DB, tb)
	}
	if l := e.live(t, "M5"); l.Source != "store" || len(l.Candles) != 31 {
		t.Fatalf("live: %s %d candles", l.Source, len(l.Candles))
	}
	code, out := call(t, "GET", e.hs.URL+"/api/v1/runs/"+jn(float64(a.Runs[0].RunID))+"/chart", "", "", nil)
	if code != 200 || out["source"] != "store" {
		t.Fatalf("run chart: %d %v", code, out)
	}
	for _, tb := range tables {
		if got := rows(t, e.st.DB, tb); !reflect.DeepEqual(got, before[tb]) {
			t.Fatalf("%s changed:\nbefore %v\n after %v", tb, before[tb], got)
		}
	}
}

// The console's signal feed reads the newest stored rows of the pair, at most the limit.
func TestConsoleSignalFeedReadsTheStore(t *testing.T) {
	e := newStoreEnv(t)
	at := testNow().Add(-time.Hour)
	for i := range 12 {
		storeSignal(t, e.st.DB, "M5", at.Add(-time.Duration(i)*5*time.Minute), "buy")
	}
	storeSignal(t, e.st.DB, "H1", at.Add(time.Minute), "sell") // another timeframe
	if _, err := e.st.DB.Exec(`UPDATE signals SET verdict = 'alert', reason = 'trend agrees', notified = 1 WHERE time = $1`, db.TS(at)); err != nil {
		t.Fatal(err)
	}
	get := func(limit string) (int, []any) {
		t.Helper()
		code, out := call(t, "GET", e.hs.URL+"/api/v1/signals?instrument=WTICO%2FUSD&granularity=M5&limit="+limit, "", "", nil)
		rows, _ := out["signals"].([]any)
		return code, rows
	}
	code, got := get("2")
	row := func(at time.Time, verdict, reason any, notified float64) map[string]any {
		return map[string]any{"instrument": "WTICO/USD", "granularity": "M5", "time": at.Format(marketdata.EngineTime), "kind": "supertrend-flip",
			"signal": "buy", "price": 70.0, "verdict": verdict, "reason": reason, "notified": notified}
	}
	want := []any{row(at, "alert", "trend agrees", 1), row(at.Add(-5*time.Minute), nil, nil, 0)}
	if code != 200 || !reflect.DeepEqual(got, want) {
		t.Fatalf("the newest stored rows of the pair:\n got %d %v\nwant %v", code, got, want)
	}
	// a limit outside 1 to 100 reads 10 rows, as in the engine
	for _, limit := range []string{"", "0", "-1", "101", "x"} {
		if code, got := get(limit); code != 200 || len(got) != 10 {
			t.Fatalf("limit %q: %d with %d rows, want 10", limit, code, len(got))
		}
	}
	if code, got := get("100"); code != 200 || len(got) != 12 {
		t.Fatalf("limit 100: %d with %d rows, want all 12", code, len(got))
	}
	if _, err := e.st.DB.Exec(`DROP TABLE signals`); err != nil {
		t.Fatal(err)
	}
	if code, _ := get("6"); code != 500 {
		t.Fatalf("a failed store read answers %d, want 500", code)
	}
}

// The signal feed, /live, the instrument page, the Desk, an operator run, the event stream digest
// and get_recent_signals read the stored rows, and the old feed path is gone.
func TestSignalReadsUseTheStore(t *testing.T) {
	e := newStoreEnv(t)
	ctx := t.Context()
	stored := e.bars(t, "M5", 5*time.Minute, 300, testNow().Add(-5*time.Minute))
	seedAccount(t, e.st)
	if _, _, err := settings.Write(ctx, e.st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	get := func(path string, want int) map[string]any {
		t.Helper()
		code, out := call(t, "GET", e.hs.URL+"/api/v1/"+path, "", "", nil)
		if code != want {
			t.Fatalf("%s: %d %v, want %d", path, code, out, want)
		}
		return out
	}
	first := func(rows any) any {
		t.Helper()
		if l, _ := rows.([]any); len(l) > 0 {
			return l[0].(map[string]any)["signal"]
		}
		return nil
	}
	tc := &queue.ToolContext{}
	tc.Snapshot.Instrument, tc.Snapshot.Granularity = "WTICO/USD", "M5"
	agent := queue.Agent{ID: "a1", Instrument: "WTICO/USD", Granularity: "M5"}
	storeSignal(t, e.st.DB, "H1", stored[298].Time, "from H1")
	digest := ""
	for i := range 3 { // each round stores a new newest flip
		want, at := fmt.Sprintf("flip %d", i), stored[290+i].Time
		storeSignal(t, e.st.DB, "M5", at, want)

		if got := first(get("signals?instrument=WTICO%2FUSD&granularity=M5", 200)["signals"]); got != want {
			t.Errorf("round %d: the feed shows %v, want %s", i, got, want)
		}
		get("engine/signals?instrument=WTICO%2FUSD&granularity=M5", 404)
		if a := e.live(t, "M5"); len(a.Signals) != i+1 || a.Signals[0].Signal != want {
			t.Errorf("round %d: /live shows %+v, want %s", i, a.Signals, want)
		}
		if page := get("instruments/wtico-usd", 200)["signals"].([]any); len(page) != i+2 || page[1].(map[string]any)["signal"] != want {
			t.Errorf("round %d: the instrument page shows %v, want %s after the H1 signal", i, page, want)
		}
		// the Desk shows the signal of the watched timeframe, also when another timeframe has a newer one
		row := get("desk", 200)["instruments"].([]any)[0].(map[string]any)
		if row["lastSignal"] != want || !sameTime(row["lastSignalAt"], at.Format(time.RFC3339)) {
			t.Errorf("round %d: the Desk shows %v at %v, want %s", i, row["lastSignal"], row["lastSignalAt"], want)
		}
		snap, err := e.srv.operatorSnapshot(ctx, agent)
		var p struct{ Flip map[string]any }
		if err != nil || json.Unmarshal(snap, &p) != nil || p.Flip["signal"] != want {
			t.Errorf("round %d: the operator run has the flip %v, want %s: %v", i, p.Flip, want, err)
		}
		d, ok := e.srv.signalDigest(ctx, "WTICO/USD")
		if !ok || d == digest {
			t.Errorf("round %d: a new stored row changes the digest: %s %v", i, d, ok)
		}
		digest = d
		out, err := e.srv.gw.Exec(ctx, 0, 0, tc, "get_recent_signals", nil)
		var tool struct{ Signals []any }
		if err != nil || json.Unmarshal([]byte(out), &tool) != nil || first(tool.Signals) != want {
			t.Errorf("round %d: get_recent_signals answers %s, want %s: %v", i, out, want, err)
		}
	}

	// a failed read keeps the digest baseline and the Desk row's own signal, and gives an operator run no flip
	if _, err := e.st.DB.ExecContext(ctx, `DROP TABLE signals`); err != nil {
		t.Fatal(err)
	}
	if d, ok := e.srv.signalDigest(ctx, "WTICO/USD"); ok {
		t.Errorf("a failed read reports the digest %s", d)
	}
	own := "own"
	rows := []deskRow{{Symbol: "WTICO/USD", LastSignal: &own}}
	e.srv.overlayLive(ctx, rows, map[string]time.Time{"WTICO/USD|M5": stored[299].Time})
	if rows[0].LastSignal != &own || !rows[0].Live {
		t.Errorf("a failed read changes the Desk row: %+v", rows[0])
	}
	if flip := e.srv.newestFlip(ctx, agent, stored[299].Time); flip != nil {
		t.Errorf("a failed read gives the flip %v", flip)
	}
	get("instruments/wtico-usd/live?granularity=M5", 500)
	get("instruments/wtico-usd", 500)
}

// An unreadable timeframe row must not count as an instrument without signals, because that replaces the baseline.
func TestSignalDigestFailsOnAnUnreadableTimeframe(t *testing.T) {
	e := newStoreEnv(t)
	if _, err := e.st.DB.Exec(`DROP TABLE candles; CREATE TABLE candles (instrument TEXT, granularity TEXT); INSERT INTO candles VALUES ('WTICO/USD', NULL)`); err != nil {
		t.Fatal(err)
	}
	if d, ok := e.srv.signalDigest(t.Context(), "WTICO/USD"); ok {
		t.Errorf("an unreadable timeframe reports the digest %s", d)
	}
}
