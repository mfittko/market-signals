package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const (
	dataKeyID  = "MARKED-KEY-ID"
	dataSecret = "MARKED-SECRET"
	dataText   = "MARKED-PROVIDER-TEXT"
)

// dataService stands in for the network of the data client. Its status 0 never answers. The bars cover each interval from
// the asked start to the asked end, also at night.
type dataService struct {
	mu           sync.Mutex
	status       int
	delay        time.Duration // of each answer
	bars, prices int
}

func (s *dataService) RoundTrip(r *http.Request) (*http.Response, error) {
	q, kind := r.URL.Query(), r.URL.Path
	s.mu.Lock()
	status := s.status
	if kind == "/v2/stocks/bars" {
		s.bars++
	} else {
		s.prices++
	}
	s.mu.Unlock()
	time.Sleep(s.delay)
	if status == 0 {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	body := fmt.Sprintf(`{"code":40010001,"message":%q}`, dataText)
	if status == 200 && kind == "/v2/stocks/bars" {
		start, err1 := time.Parse(time.RFC3339, q.Get("start"))
		end, err2 := time.Parse(time.RFC3339, q.Get("end"))
		step, err3 := time.ParseDuration(strings.Replace(q.Get("timeframe"), "Min", "m", 1))
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, err
		}
		var rows []string
		for at := start; !at.After(end); at = at.Add(step) {
			rows = append(rows, fmt.Sprintf(`{"t":%q,"o":500,"h":502,"l":499,"c":501,"v":7}`, at.Format(time.RFC3339)))
		}
		body = fmt.Sprintf(`{"bars":{%q:[%s]},"next_page_token":null}`, q.Get("symbols"), strings.Join(rows, ","))
	} else if status == 200 {
		body = fmt.Sprintf(`{%q:{"latestQuote":{"bp":500,"ap":501},"latestTrade":{"t":%q,"p":500.5},"note":%q}}`, q.Get("symbols"), time.Now().UTC().Format(time.RFC3339), dataText)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *dataService) count() (bars, prices int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bars, s.prices
}

// answer sets the status of the next requests. A read can outlive the request that started it, so the lock is needed.
func (s *dataService) answer(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func dataSourceKey(context.Context) (string, string, error) { return dataKeyID, dataSecret, nil }

func dataSource(s *dataService) *marketdata.AlpacaSource {
	return marketdata.NewAlpacaSource(dataSourceKey, s, slog.New(slog.DiscardHandler))
}

func hideMarks(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "MARKED") {
		t.Errorf("%s shows a key or a text of the provider: %s", what, text)
	}
}

func TestTheSourceRoutesNameEachState(t *testing.T) {
	for _, c := range []struct {
		name          string
		noKey         bool
		status        int
		state, refuse string
	}{
		{"no key", true, 200, `"state":"off","reason":"no_key","since":null,"delay":0`, "Connect a key"},
		{"key refused", false, 401, `"state":"fault","reason":"key_refused"`, "Connect a new key of the test account."},
		{"works", false, 200, `"state":"ok","reason":null`, ""},
		{"no answer", false, 0, `"state":"fault","reason":"timeout"`, "Try again later."},
		{"a server error", false, 503, `"state":"fault","reason":"server_error"`, "Try again later."},
	} {
		synctest.Test(t, func(t *testing.T) {
			service := &dataService{status: c.status}
			source := dataSource(service)
			if c.noKey {
				source = marketdata.NewAlpacaSource(func(context.Context) (string, string, error) { return "", "", nil }, service, slog.New(slog.DiscardHandler))
			}
			call := memoryAPI(t, source)
			code, body := call("GET", "sources")
			if code != 200 || !strings.Contains(body, `"id":"alpaca"`) || !strings.Contains(body, c.state) || !strings.Contains(body, `"instruments":[]`) {
				t.Errorf("%s: %d %s", c.name, code, body)
			}
			hideMarks(t, c.name, body)
			if c.refuse != "" { // the store of this server refuses each write, so the route must refuse first
				code, body := call("POST", "sources/alpaca/first-instruments")
				if code != 409 || !strings.Contains(body, c.refuse) || !strings.Contains(body, `"code":"source_not_working"`) {
					t.Errorf("%s: the route adds funds: %d %s", c.name, code, body)
				}
				hideMarks(t, c.name, body)
			}
			if _, prices := service.count(); prices > 1 || c.noKey && prices != 0 {
				t.Errorf("%s: %d prices asked", c.name, prices)
			}
			if code, _ := call("POST", "sources/oanda/first-instruments"); code != 404 {
				t.Errorf("another source: %d", code)
			}
		})
	}
	if code, body := memoryAPI(t)("GET", "sources"); code != 200 || strings.TrimSpace(body) != `{"sources":[]}` {
		t.Errorf("a program without the source: %d %s", code, body)
	}
}

// Each poll of the page and of the tile shows the chart, and the requests keep the time between two prices.
func TestThePageAndTheTileOfAFundKeepTheRequestLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct {
			name         string
			hour         int
			bars, prices int
			last, open   string // the newest finished bar, and the unfinished bar of the page
		}{
			{"in a session", 15, 3, 10, "2000-01-03T14:55:00", "2000-01-03T15:00:00"}, // one M5 window, and for the page M1 at 15:00:10 and 15:01:06
			{"at night", 22, 2, 0, "2000-01-03T20:55:00", ""},
		} {
			service := &dataService{status: 200}
			get := memoryServer(t, dataSource(service))
			sleepUntil(c.hour, 0, 10)
			for range 50 { // 100 seconds
				for _, path := range []string{"alp-spy/live?granularity=M5", "alp-spy/live?granularity=M5&tile=1"} {
					code, body := get(path)
					last, complete := c.last, true
					if c.open != "" && !strings.Contains(path, "tile") {
						last, complete = c.open, false
					}
					var a liveAnswer
					if err := json.Unmarshal([]byte(body), &a); err != nil || code != 200 || len(a.Candles) != liveWindow || !strings.HasPrefix(a.Candles[liveWindow-1].Time, last) || a.Candles[liveWindow-1].Complete != complete {
						t.Fatalf("%s %s: %d %.300s", c.name, path, code, body)
					}
					for _, candle := range a.Candles {
						if clock := candle.Time[11:16]; clock < "14:30" || clock > "20:55" {
							t.Fatalf("%s: a bar outside the session at %s", c.name, candle.Time)
						}
					}
				}
				code, body := get("alp-spy/price")
				if c.prices > 0 && (code != 200 || !strings.Contains(body, `"mid":500.5`)) || c.prices == 0 && !strings.Contains(body, "market_closed") {
					t.Fatalf("%s: price %d %s", c.name, code, body)
				}
				hideMarks(t, "the price route", body)
				time.Sleep(2 * time.Second)
			}
			if bars, prices := service.count(); bars != c.bars || prices != c.prices {
				t.Errorf("%s: %d windows and %d prices, want %d and %d", c.name, bars, prices, c.bars, c.prices)
			}
		}
	})
}

func TestQuickChangesOfTheTimeframeKeepTheRequestLimit(t *testing.T) {
	for _, c := range []struct{ status, code, bars, prices int }{
		{200, 200, 4, 5}, // one window for each timeframe, and a price every 10 seconds
		{503, 503, 1, 1}, // the first fault starts the pause of one minute
	} {
		synctest.Test(t, func(t *testing.T) {
			service := &dataService{status: c.status}
			get := memoryServer(t, dataSource(service))
			sleepUntil(15, 0, 10) // the next bar is due at 15:01:05
			for range 8 {
				for _, frame := range []string{"M1", "M5", "M15", "M30", "M15", "M5"} {
					if code, body := get("alp-spy/live?granularity=" + frame); code != c.code {
						t.Fatalf("%s: %d %.200s", frame, code, body)
					}
					time.Sleep(time.Second)
				}
			}
			if bars, prices := service.count(); bars != c.bars || prices != c.prices {
				t.Errorf("status %d: %d windows and %d prices, want %d and %d", c.status, bars, prices, c.bars, c.prices)
			}
		})
	}
}

func TestTheRoutesOfAFundHideTheTextOfAFault(t *testing.T) {
	for status, reason := range map[int]string{401: "key_refused", 503: "server_error"} {
		synctest.Test(t, func(t *testing.T) {
			service := &dataService{status: status}
			get := memoryServer(t, dataSource(service))
			sleepUntil(15, 0, 10) // an open market, so the price is asked too
			for path, want := range map[string]string{"alp-spy/price": reason, "alp-spy/live?granularity=M5": "could not be loaded", "alp-qqq/live?granularity=M5&tile=1": "could not be loaded"} {
				code, body := get(path)
				if code < 500 || !strings.Contains(body, want) {
					t.Errorf("%d, %s: %d %s", status, path, code, body)
				}
				hideMarks(t, path, body)
			}
			if bars, prices := service.count(); bars+prices == 0 {
				t.Error("the service was not asked")
			}
		})
	}
}

func TestPredictNamesTheReasonForAFund(t *testing.T) {
	d := testutil.RowDB(func(string, []driver.NamedValue) []driver.Value { return nil })
	defer d.Close()
	w := httptest.NewRecorder()
	New(Config{Feeds: marketdata.NewFeeds(d)}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler().
		ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/predict", strings.NewReader(`{"instrument":"ALP/SPY","granularity":"M5"}`)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), settings.ErrNoSignals.Error()) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestAHangingAlpacaHoldsUpNoMarketOfToday(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, oanda := &dataService{}, &clockSource{id: marketdata.SourceOanda}
		get := memoryServer(t, oanda, dataSource(service))
		sleepUntil(15, 0, 10)
		var funds, markets sync.WaitGroup
		for _, fund := range []string{"spy", "qqq", "gld", "uso"} {
			for _, path := range []string{"live?granularity=M5", "live?granularity=M5&tile=1", "price"} {
				funds.Go(func() {
					start := time.Now()
					if code, body := get("alp-" + fund + "/" + path); code < 500 || time.Since(start) > time.Second {
						t.Errorf("%s %s: %d %s after %s", fund, path, code, body, time.Since(start))
					}
				})
			}
		}
		synctest.Wait() // all funds wait now
		start := time.Now()
		for _, path := range []string{"live?granularity=M5", "live?granularity=M5&tile=1", "price"} {
			markets.Go(func() {
				if code, body := get("xau-usd/" + path); code != 200 || time.Since(start) != 0 {
					t.Errorf("a market of today, %s: %d %.200s after %s", path, code, body, time.Since(start))
				}
			})
		}
		markets.Wait()
		funds.Wait()
		// the callers have given up, and the service still gets its pause of one minute
		time.Sleep(20 * time.Second)
		for range 20 {
			if code, body := get("alp-gld/price"); code != 502 || !strings.Contains(body, `"error":"timeout"`) {
				t.Errorf("price: %d %s", code, body)
			}
			time.Sleep(2 * time.Second)
		}
		if bars, prices := service.count(); bars+prices != 1 {
			t.Errorf("%d requests to a service that hangs, want 1", bars+prices)
		}
	})
}

// The client sends one request at a time, so the last window of four funds waits for seven answers.
func TestFourTilesOfASlowAlpacaAllGetTheirChart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := &dataService{status: 200, delay: time.Second}
		get := memoryServer(t, dataSource(service))
		sleepUntil(15, 0, 10)
		start, funds := time.Now(), []string{"spy", "qqq", "gld", "uso"}
		var polls sync.WaitGroup
		for _, path := range []string{"price", "live?granularity=M5&tile=1"} {
			for _, fund := range funds {
				polls.Go(func() { get("alp-" + fund + "/" + path) })
			}
			synctest.Wait() // the prices are first in the queue, so the windows end after 5 to 8 s
		}
		polls.Wait()
		time.Sleep(time.Until(start.Add(9 * time.Second)))
		for _, fund := range funds {
			if code, body := get("alp-" + fund + "/live?granularity=M5&tile=1"); code != 200 {
				t.Errorf("%s: %d %.200s", fund, code, body)
			}
		}
		if bars, prices := service.count(); bars != 4 || prices != 4 {
			t.Errorf("%d windows and %d prices asked, want 4 and 4", bars, prices)
		}
	})
}

// fundServer is an api on a real store with a source that reads the stored key.
func fundServer(t *testing.T, d *sql.DB, service http.RoundTripper, log io.Writer) func(method, path string) (int, string) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(log, nil))
	feeds := marketdata.NewFeeds(d, marketdata.NewAlpacaSource(marketdata.StoredAlpacaKey(d), service, logger))
	h := New(Config{Feeds: feeds, FeedHealth: &marketdata.FeedHealth{}}, queue.NewDB(d), logger).Handler()
	return func(method, path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/"+path, nil))
		return w.Code, w.Body.String()
	}
}

func storeDataKey(t *testing.T, d *sql.DB, id any) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, map[string]any{settings.AlpacaKeyID: id, settings.AlpacaSecret: dataSecret}, nil); err != nil {
		t.Fatal(err)
	}
}

func storedFunds(t *testing.T, d *sql.DB) (out string) {
	t.Helper()
	if err := d.QueryRow(`SELECT coalesce(group_concat(symbol || ' ' || source || ' ' || coalesce(provider_symbol, '-') || ' ' || kind || ' ' || name, '|' ORDER BY symbol), '') FROM instruments WHERE source = 'alpaca'`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

const fourFunds = "ALP/GLD alpaca GLD etf Gold fund (GLD, Alpaca, one exchange)|ALP/QQQ alpaca QQQ etf Nasdaq 100 fund (QQQ, Alpaca, one exchange)|" +
	"ALP/SPY alpaca SPY etf S&P 500 fund (SPY, Alpaca, one exchange)|ALP/USO alpaca USO etf Oil fund (USO, Alpaca, one exchange)"

func TestAnInstallationWithoutAKeySendsNothing(t *testing.T) {
	d, service := testutil.DB(t), &dataService{status: 200}
	seedAccount(t, queue.NewDB(d))
	if _, err := d.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('XAU/USD','Gold','metals')`); err != nil {
		t.Fatal(err)
	}
	call := fundServer(t, d, service, io.Discard)
	if code, body := call("GET", "sources"); code != 200 || !strings.Contains(body, `"state":"off","reason":"no_key"`) {
		t.Errorf("sources: %d %s", code, body)
	}
	if code, body := call("GET", "health"); code != 200 || !strings.Contains(body, `"degraded":[]`) {
		t.Errorf("health: %d %s", code, body)
	}
	if code, body := call("POST", "sources/alpaca/first-instruments"); code != 409 || storedFunds(t, d) != "" {
		t.Errorf("add: %d %s", code, body)
	}
	for _, path := range []string{"desk", "instruments/xau-usd", "alpaca", "settings"} {
		if code, body := call("GET", path); code != 200 {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if bars, prices := service.count(); bars+prices != 0 {
		t.Errorf("%d requests without a key", bars+prices)
	}
}

func TestOneClickAddsTheFourFunds(t *testing.T) {
	d, service, log := testutil.DB(t), &dataService{status: 200}, &lockedBuffer{}
	seedAccount(t, queue.NewDB(d))
	storeDataKey(t, d, dataKeyID)
	call := fundServer(t, d, service, log)
	if code, body := call("GET", "sources"); code != 200 || !strings.Contains(body, `"state":"ok"`) || storedFunds(t, d) != "" {
		t.Fatalf("before the click: %d %s, stored %q", code, body, storedFunds(t, d))
	}

	// the program ends inside the transaction
	stop := errors.New("stop")
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error {
		if err := marketdata.AddAlpacaFunds(t.Context(), tx); err != nil {
			t.Error(err)
		}
		return stop
	}); err != stop || storedFunds(t, d) != "" {
		t.Fatalf("after a stop: %v, stored %q", err, storedFunds(t, d))
	}

	var clicks sync.WaitGroup
	for range 2 {
		clicks.Go(func() {
			if code, body := call("POST", "sources/alpaca/first-instruments"); code != 200 || strings.Count(body, `"symbol":"ALP/`) != 4 {
				t.Errorf("click: %d %s", code, body)
			}
		})
	}
	clicks.Wait()
	// a second start of the same program on the same database
	call = fundServer(t, d, service, log)
	if code, _ := call("POST", "sources/alpaca/first-instruments"); code != 200 {
		t.Errorf("click after a new start: %d", code)
	}
	if got := storedFunds(t, d); got != fourFunds {
		t.Errorf("stored %s", got)
	}

	for _, path := range []string{"sources", "health", "desk", "settings", "alpaca", "instruments/alp-spy", "instruments/alp-spy/live?granularity=M5", "instruments/alp-uso/live?granularity=M5&tile=1", "instruments/alp-spy/price"} {
		code, body := call("GET", path)
		// a slow runner can need more than newSourceWait, and the next request joins the running read
		for tries := 1; tries < 10 && (strings.Contains(body, `"code":"candles_loading"`) || strings.Contains(body, `"error":"timeout"`)); tries++ {
			code, body = call("GET", path)
		}
		if closed := strings.Contains(body, "market_closed"); code != 200 && !closed {
			t.Errorf("%s: %d %.300s", path, code, body)
		}
		hideMarks(t, path, body)
	}
	var candles int
	if err := d.QueryRow(`SELECT count(*) FROM candles`).Scan(&candles); err != nil || candles != 0 {
		t.Errorf("%d stored bars, %v", candles, err)
	}

	// each route asks a new program during a fault, so no kept window or price answers
	for i, status := range []int{401, 503} {
		service.answer(status)
		storeDataKey(t, d, fmt.Sprint(dataKeyID, "-fault-", i))
		faulty := fundServer(t, d, service, log)
		for path, want := range map[string]int{"instruments/alp-spy/price": 502, "instruments/alp-spy/live?granularity=M5": 503, "instruments/alp-uso/live?granularity=M5&tile=1": 503, "desk": 200, "health": 200} {
			code, body := faulty("GET", path)
			if code != want {
				t.Errorf("%s during a fault %d: %d %.300s", path, status, code, body)
			}
			hideMarks(t, path, body)
		}
	}

	// a refused key, then a new one, without a new start
	service.answer(401)
	storeDataKey(t, d, dataKeyID+"-2")
	if code, body := call("GET", "sources"); code != 200 || !strings.Contains(body, `"reason":"key_refused"`) || strings.Contains(body, "MARKED") {
		t.Errorf("refused key: %d %s", code, body)
	}
	service.answer(200)
	storeDataKey(t, d, dataKeyID+"-3")
	if code, body := call("GET", "sources"); code != 200 || !strings.Contains(body, `"state":"ok"`) || strings.Count(body, `"symbol":"ALP/`) != 4 {
		t.Errorf("new key: %d %s", code, body)
	}
	storeDataKey(t, d, nil)
	if _, body := call("GET", "sources"); !strings.Contains(body, `"state":"off"`) || strings.Count(body, `"symbol":"ALP/`) != 4 {
		t.Errorf("removed key: %s", body)
	}
	hideMarks(t, "the log", log.String())
}

func TestTheSettingsRouteLimitsTheWatchedPairsOfAlpaca(t *testing.T) {
	d := testutil.DB(t)
	s := stockServer(d, newStocks(), io.Discard)
	for _, ticker := range []string{"T0", "T1", "T2", "T3", "T4", "NEW", "NEW0", "NEW1"} {
		storedStock(t, d, ticker, "stock")
	}
	// one pair of oanda, n pairs of Alpaca in all four timeframes, and the others
	pairs := func(n int, others ...string) string {
		list := []string{"WTICO/USD|H1"}
		for i := range n {
			list = append(list, fmt.Sprintf("ALP/T%d|%s", i/4, []string{"M1", "M5", "M15", "M30"}[i%4]))
		}
		return strings.Join(append(list, others...), ",")
	}
	revision := func() int64 {
		snap, err := settings.Load(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		return snap.Revision
	}
	body := func(base int64, watchers string) string {
		return fmt.Sprintf(`{"baseRevision":%d,"watchers":%q}`, base, watchers)
	}
	const limit = "409 alpaca_pair_limit"
	patch := func(watchers, code, recovery string) {
		t.Helper()
		before := revision()
		if got := want(t, s, "PATCH", "/api/v1/settings", body(before, watchers), code); !strings.Contains(got, recovery) || (revision() == before) != (code != "200") {
			t.Errorf("%s: no recovery in %s, or revision %d after %d", watchers, got, revision(), before)
		}
	}
	patch(pairs(20), "200", "")
	patch(pairs(20, "ALP/NEW|M5"), limit, "Stop watching another Alpaca pair first.")
	patch(pairs(1, "ALP/NEW|H1"), "400 alpaca_timeframe", "Choose M1, M5, M15 or M30.")
	patch(pairs(1, "ALA/NEW|M5"), "409 market_without_signals", settings.ErrNoSignals.Error())
	patch(pairs(19), "200", "")

	// two tabs add another pair at once
	base, codes := revision(), make([]string, 2)
	var both sync.WaitGroup
	for i := range codes {
		both.Go(func() {
			codes[i] = answer(send(s, "PATCH", "/api/v1/settings", body(base, pairs(19, fmt.Sprintf("ALP/NEW%d|M5", i)))))
		})
	}
	both.Wait()
	if slices.Sort(codes); !slices.Equal(codes, []string{"200", "409 stale_base_revision"}) {
		t.Errorf("two requests at once: %q", codes)
	}
	patch(pairs(19, "ALP/NEW0|M5", "ALP/NEW1|M5"), limit, "Stop watching another Alpaca pair first.")

	// a store with more pairs, and with pairs of the missing T5 and T6, can remove one, and it can add one of oanda
	testutil.StoreSettings(t, d, map[string]any{"watchers": pairs(25)})
	patch(pairs(24), "200", "")
	patch(pairs(23, "ALP/NEW|M5"), limit, "Stop watching another Alpaca pair first.")
	patch(pairs(24, "XAU/USD|M5"), "200", "")

	// an old tab adds a pair of an instrument that another tab removed, which changed no setting and so no revision
	const missing, again = "409 alpaca_instrument_missing", "Add it again in Settings, tab Providers."
	patch(pairs(1), "200", "")
	base = revision()
	want(t, s, "DELETE", addRoute+"/NEW", "", "200")
	if got := want(t, s, "PATCH", "/api/v1/settings", body(base, pairs(1, "ALP/NEW|M30")), missing); !strings.Contains(got, again) || revision() != base {
		t.Errorf("an old tab: no recovery in %s, or revision %d after %d", got, revision(), base)
	}
	patch(pairs(1, "ALP/t0|M5"), missing, again)
	storedStock(t, d, "NEW", "stock")
	patch(pairs(1, "ALP/NEW|M30"), "200", "")

	// an enabled flat bot without a list trades every watched pair
	testutil.StoreSettings(t, d, map[string]any{"watchers": pairs(1), "bot": map[string]any{"enabled": true}})
	patch(pairs(1, "ALP/NEW|M5"), "409 market_without_signals", "Name the pairs of the bot in bot.watchers or switch it off first.")
	patch(pairs(1, "ALP/NEW|H1"), "400 alpaca_timeframe", "Choose M1, M5, M15 or M30.")
}
