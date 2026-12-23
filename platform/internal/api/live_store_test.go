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
	"net/url"
	"reflect"
	"strings"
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

// storeEnv is a server on a fresh store with a fake engine and a fake candle provider, both counting requests.
type storeEnv struct {
	st         *queue.Store
	srv        *Server
	hs         *httptest.Server
	eng        *httptest.Server
	chartCalls atomic.Int32 // engine /api/chart requests
	upCalls    atomic.Int32 // candle provider requests
	upFail     atomic.Bool  // the provider answers 500 while set
	upBars     []marketdata.Candle
	upRaw      string           // when set, the provider sends this body instead of upBars
	engSignals []map[string]any // the engine's /api/signals rows
	sigCalls   atomic.Int32     // engine /api/signals requests
	sigQuery   atomic.Value     // the url.Values of the last one
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	e := &storeEnv{st: queue.NewDB(testutil.DB(t))}
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chart":
			e.chartCalls.Add(1)
			io.WriteString(w, `{"candles":[{"time":"2026-01-01T10:00:00Z","open":1,"high":2,"low":1,"close":1.5,"volume":1}],"quote":{"last":1.5}}`)
		case "/api/signals":
			e.sigCalls.Add(1)
			e.sigQuery.Store(r.URL.Query())
			json.NewEncoder(w).Encode(map[string]any{"signals": e.engSignals})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(eng.Close)
	e.eng = eng
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.upCalls.Add(1)
		if e.upFail.Load() || r.URL.Query().Get("count") != "3" {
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
	if _, err := e.st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`); err != nil {
		t.Fatal(err)
	}
	e.srv = New(Config{WorkerToken: "w", IngestToken: "i", EngineURL: eng.URL, CandlesURL: up.URL}, e.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.hs = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.hs.Close)
	return e
}

// bars stores n WTICO/USD bars of granularity step, the newest opening at newest, and returns them oldest first.
func (e *storeEnv) bars(t *testing.T, gran string, step time.Duration, n int, newest time.Time) []marketdata.Candle {
	t.Helper()
	var cs []marketdata.Candle
	for i := n - 1; i >= 0; i-- {
		p := 70 + float64(i%7)/10 + float64(i)/1000
		cs = append(cs, marketdata.Candle{Time: newest.Add(-time.Duration(i) * step), Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i%5), Complete: true})
	}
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
	storeSignal(t, e.st.DB, "M5", stored[25].Time, "buy")                 // the engine overlay row for this bar and kind wins
	storeSignal(t, e.st.DB, "M5", stored[0].Time.Add(-time.Hour), "sell") // before the first candle
	storeSignal(t, e.st.DB, "H1", stored[22].Time, "sell")                // another timeframe
	e.engSignals = []map[string]any{
		{"time": stored[25].Time.Format(time.RFC3339), "granularity": "M5", "kind": "supertrend-flip", "signal": "sell"},
		{"time": stored[26].Time.Format(time.RFC3339), "granularity": "H1", "kind": "supertrend-flip", "signal": "buy"},
		{"time": stored[0].Time.Add(-time.Hour).Format(time.RFC3339), "granularity": "M5", "kind": "volume-impulse", "signal": "up"},
	}

	a := e.live(t, "M5")
	if a.Source != "store" || e.chartCalls.Load() != 0 {
		t.Fatalf("source %q with %d engine chart calls; want the store and none", a.Source, e.chartCalls.Load())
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
	if e.upCalls.Load() != 2 {
		t.Fatalf("past 8 s the tail is read again: %d requests", e.upCalls.Load())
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
	e.srv = New(Config{EngineURL: e.srv.cfg.EngineURL, CandlesURL: e.srv.cfg.CandlesURL}, e.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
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

func TestLiveAnswersStaleWithoutAFreshStore(t *testing.T) {
	e := newStoreEnv(t)
	e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(-20*time.Minute)) // the newest bar opened 4 bars ago
	// an old store, a pair the keeper does not keep and an unknown granularity
	for _, gran := range []string{"M5", "M15", "X7"} {
		code, out := call(t, "GET", e.hs.URL+"/api/v1/instruments/wtico-usd/live?granularity="+gran, "", "", nil)
		wantStale(t, "live "+gran, code, out, gran)
	}
	if e.chartCalls.Load()+e.upCalls.Load() != 0 {
		t.Fatalf("a stale store calls neither the engine nor the provider: %d chart, %d tail", e.chartCalls.Load(), e.upCalls.Load())
	}
}

func TestLiveAnswersFromAFreshStoreWithTheCandleFlagUnset(t *testing.T) {
	e := newStoreEnv(t)
	e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(-5*time.Minute))
	if a := e.live(t, "M5"); a.Source != "store" || len(a.Candles) != 30 || e.chartCalls.Load() != 0 {
		t.Fatalf("the store answers whatever the flag: %s, %d candles, %d chart calls", a.Source, len(a.Candles), e.chartCalls.Load())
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
	if e.chartCalls.Load() != 0 {
		t.Fatalf("a stale store reads no engine chart: %d calls", e.chartCalls.Load())
	}
}

func TestOperatorRunAnswersStaleWithoutAFreshStore(t *testing.T) {
	for name, newest := range map[string]time.Duration{"old store": -time.Hour, "fresh store under 120 bars": -5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			e := newStoreEnv(t)
			e.candleAgent(t)
			e.bars(t, "M5", 5*time.Minute, 30, testNow().Add(newest))
			code, out := call(t, "POST", e.hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"engine"}`, nil)
			wantStale(t, "operator run", code, out, "M5")
			if e.chartCalls.Load() != 0 {
				t.Fatalf("a stale store reads no engine chart: %d calls", e.chartCalls.Load())
			}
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
	if err != nil || src != "store" || len(c) != 60 || e.chartCalls.Load() != 0 {
		t.Fatalf("the newest 60 stored bars with no engine call: %v %s %d %d", err, src, len(c), e.chartCalls.Load())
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

// The console's signal feed reads the stored rows only while jobOwner.alerts is go; otherwise the engine answers. The
// old path of a console tab from before a deploy answers the same.
func TestConsoleSignalFeedFollowsTheAlertsOwner(t *testing.T) {
	for _, path := range []string{"/api/v1/signals", "/api/v1/engine/signals"} {
		t.Run(path, func(t *testing.T) { signalFeedFollowsTheAlertsOwner(t, path) })
	}
}

func signalFeedFollowsTheAlertsOwner(t *testing.T, path string) {
	e := newStoreEnv(t)
	at := testNow().Add(-time.Hour)
	for i := range 12 {
		storeSignal(t, e.st.DB, "M5", at.Add(-time.Duration(i)*5*time.Minute), "buy")
	}
	storeSignal(t, e.st.DB, "H1", at.Add(time.Minute), "sell") // another timeframe
	if _, err := e.st.DB.Exec(`UPDATE signals SET verdict = 'alert', reason = 'trend agrees', notified = 1 WHERE time = $1`, db.TS(at)); err != nil {
		t.Fatal(err)
	}
	e.engSignals = []map[string]any{{"signal": "from the engine"}}
	get := func(limit string) (int, []any) {
		t.Helper()
		code, out := call(t, "GET", e.hs.URL+path+"?instrument=WTICO%2FUSD&granularity=M5&limit="+limit, "", "", nil)
		rows, _ := out["signals"].([]any)
		return code, rows
	}
	own := func(owner string) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), e.st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): owner}, nil); err != nil {
			t.Fatal(err)
		}
	}

	for i, owner := range []string{"", "node"} {
		if owner != "" {
			own(owner)
		}
		code, got := get("6")
		if code != 200 || len(got) != 1 || got[0].(map[string]any)["signal"] != "from the engine" || int(e.sigCalls.Load()) != i+1 {
			t.Fatalf("owner %q reads the engine: %d %v, %d calls", owner, code, got, e.sigCalls.Load())
		}
		if q, want := e.sigQuery.Load(), (url.Values{"instrument": {"WTICO/USD"}, "granularity": {"M5"}, "limit": {"6"}}); !reflect.DeepEqual(q, want) {
			t.Fatalf("owner %q: the engine got the query %v, want %v", owner, q, want)
		}
	}

	own("go")
	calls := e.sigCalls.Load()
	e.eng.Close()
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
	if n := e.sigCalls.Load(); n != calls {
		t.Fatalf("the engine got %d signal calls while Go owns alerts", n-calls)
	}
}

// With jobOwner.alerts = go, /live, the Desk row, the operator snapshot's flip and the event stream digest read the
// stored rows and make no engine /api/signals call; with the flag unset they ask the engine, as before.
func TestSignalReadsFollowTheAlertsOwner(t *testing.T) {
	for _, owner := range []string{"", "go"} {
		t.Run("owner="+owner, func(t *testing.T) {
			e := newStoreEnv(t)
			ctx := context.Background()
			stored, _, _ := m5Store(t, e)
			storeSignal(t, e.st.DB, "M5", stored[290].Time, "sell")
			e.engSignals = []map[string]any{{"time": stored[295].Time.Format(time.RFC3339), "granularity": "M5", "kind": "supertrend-flip", "signal": "buy"}}
			want, wantAt, wantRows := "buy", stored[295].Time, 2
			if owner == "go" {
				if _, _, err := settings.Write(ctx, e.st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}, nil); err != nil {
					t.Fatal(err)
				}
				want, wantAt, wantRows = "sell", stored[290].Time, 1
			}

			a := e.live(t, "M5")
			if len(a.Signals) != wantRows || a.Signals[0].Signal != want || a.Signals[0].Time != wantAt.Format(marketdata.EngineTime) {
				t.Fatalf("/live: %+v", a.Signals)
			}
			if sig, at := e.srv.fetchSignal(ctx, t.Name(), "WTICO/USD", "M5"); sig == nil || *sig != want || !at.Equal(wantAt) {
				t.Fatalf("Desk row: %v %v", sig, at)
			}
			if flip := e.srv.newestFlip(ctx, queue.Agent{Instrument: "WTICO/USD", Granularity: "M5"}, stored[299].Time); flip == nil || flip["signal"] != want {
				t.Fatalf("snapshot flip: %v", flip)
			}
			before, ok := e.srv.signalDigest(ctx, "WTICO/USD")
			e.engSignals[0]["signal"] = "sell" // the engine's answer changes
			after, ok2 := e.srv.signalDigest(ctx, "WTICO/USD")
			if !ok || !ok2 || (before != after) != (owner == "") {
				t.Fatalf("digest follows the engine only while Node owns alerts: %s %s", before, after)
			}
			if owner == "go" {
				storeSignal(t, e.st.DB, "M5", stored[296].Time, "buy") // a new stored row
				if d, ok := e.srv.signalDigest(ctx, "WTICO/USD"); !ok || d == after {
					t.Fatalf("a new stored row changes the digest: %s", d)
				}
				// a failed store read keeps the digest baseline and gives no Desk signal
				if _, err := e.st.DB.ExecContext(ctx, `DROP TABLE signals`); err != nil {
					t.Fatal(err)
				}
				if d, ok := e.srv.signalDigest(ctx, "WTICO/USD"); ok {
					t.Fatalf("a failed store read reports ok: %s", d)
				}
				if sig, at := e.srv.fetchSignal(ctx, t.Name()+"/failed", "WTICO/USD", "M5"); sig != nil || at != nil {
					t.Fatalf("a failed store read gives a Desk signal: %v %v", sig, at)
				}
			}
			if n := e.sigCalls.Load(); (n == 0) != (owner == "go") {
				t.Fatalf("engine /api/signals calls: %d", n)
			}
		})
	}
}
