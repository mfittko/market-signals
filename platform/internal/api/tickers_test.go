package api

import (
	"cmp"
	"context"
	"database/sql"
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
	appleAsset  = `{"class":"us_equity","exchange":"NASDAQ","symbol":"AAPL","name":"Apple Inc. Common Stock","status":"active","note":"` + dataText + `"}`
	appleStored = "ALP/AAPL alpaca AAPL stock Apple Inc. Common Stock (AAPL, Alpaca, one exchange)"
	addRoute    = "/api/v1/sources/alpaca/instruments"
)

// stockNetwork stands behind the address guards of both clients. It knows each ticker as an active stock with the name of
// Apple, unless assets holds another status and body.
type stockNetwork struct {
	dataService
	mu     sync.Mutex
	asked  []string // host and path, and the symbol of a data request
	at     []time.Time
	assets map[string]string // ticker -> "status body"
	bad    map[string]int    // ticker -> status of its data requests
	during func()            // runs while an asset request is under way
}

func (n *stockNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	ticker := r.URL.Query().Get("symbols")
	n.mu.Lock()
	n.asked, n.at = append(n.asked, strings.TrimSpace(r.URL.Host+r.URL.Path+" "+ticker)), append(n.at, time.Now())
	n.mu.Unlock()
	answer := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if r.URL.Host == "paper-api.alpaca.markets" {
		if n.during != nil {
			n.during()
		}
		if err := r.Context().Err(); err != nil { // as the network of Go does
			return nil, err
		}
		ticker = strings.TrimPrefix(r.URL.Path, "/v2/assets/")
		if own, ok := n.assets[ticker]; ok {
			var status int
			fmt.Sscan(own[:3], &status)
			return answer(status, own[4:])
		}
		return answer(200, strings.Replace(appleAsset, "AAPL", ticker, 1))
	}
	if status := n.bad[ticker]; status != 0 {
		return answer(status, `{"message":"`+dataText+`"}`)
	}
	res, err := n.dataService.RoundTrip(r)
	if err != nil || ticker != "BRKB" {
		return res, err
	}
	body, err := io.ReadAll(res.Body) // another company has other prices
	res.Body = io.NopCloser(strings.NewReader(strings.NewReplacer(`"bp":500,"ap":501`, `"bp":20,"ap":21`, `"p":500.5`, `"p":20.5`, `"o":500,"h":502,"l":499,"c":501`, `"o":20,"h":22,"l":19,"c":21`).Replace(string(body))))
	return res, err
}

func (n *stockNetwork) requests() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.asked)
}

func newStocks() *stockNetwork { return &stockNetwork{dataService: dataService{status: 200}} }

func stockServer(d *sql.DB, n *stockNetwork, log io.Writer) *Server {
	logger := slog.New(slog.NewTextHandler(log, nil))
	feeds := marketdata.NewFeeds(d, marketdata.NewAlpacaSource(marketdata.StoredAlpacaKey(d), n, logger))
	s := New(Config{Feeds: feeds, FeedHealth: &marketdata.FeedHealth{}}, queue.NewDB(d), logger)
	s.alpacaNetwork = n
	return s
}

func connectStocks(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, map[string]any{settings.AlpacaKeyID: dataKeyID, settings.AlpacaSecret: dataSecret,
		settings.AlpacaAccount: map[string]any{"id": alpacaID, "number": ""}}, nil); err != nil {
		t.Fatal(err)
	}
}

func addBody(ticker string, confirm bool) string {
	return fmt.Sprintf(`{"ticker":%q,"confirm":%v}`, ticker, confirm)
}

// want sends a request and compares the status with the code. It returns the body.
func want(t *testing.T, s *Server, method, path, body, code string) string {
	t.Helper()
	w := send(s, method, path, body)
	if got := answer(w); got != code {
		t.Errorf("%s %s %s: %d %.300s, want %s", method, path, body, w.Code, w.Body, code)
	}
	hideMarks(t, path, w.Body.String())
	return strings.TrimSpace(w.Body.String())
}

func storedStock(t *testing.T, d *sql.DB, ticker, kind string) {
	t.Helper()
	market := map[string]string{"stock": "stocks", "etf": "funds"}[kind]
	addInstrument(t, d, marketdata.Instrument{Symbol: marketdata.NewSymbol(marketdata.SourceAlpaca, ticker), Name: "Stored " + ticker, Market: market, Source: marketdata.SourceAlpaca, ProviderSymbol: ticker, Kind: kind})
}

func TestAStockIsStoredOnlyAfterTheConfirmationAndWorksAsAFund(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, n := testutil.DB(t), newStocks()
		seedAccount(t, queue.NewDB(d))
		connectStocks(t, d)
		s := stockServer(d, n, io.Discard)
		if got := want(t, s, "POST", addRoute, `{"ticker":"aapl"}`, "200"); got != `{"asset":{"exchange":"NASDAQ","name":"Apple Inc. Common Stock","ticker":"AAPL"}}` || storedFunds(t, d) != "" {
			t.Errorf("before the confirmation: %s, stored %q", got, storedFunds(t, d))
		}
		const added = `{"instruments":[{"symbol":"ALP/AAPL","name":"Apple Inc. Common Stock (AAPL, Alpaca, one exchange)","ticker":"AAPL"}],"ok":true}`
		if got := want(t, s, "POST", addRoute, addBody("AAPL", true), "200"); got != added || storedFunds(t, d) != appleStored {
			t.Errorf("added: %s, stored %q", got, storedFunds(t, d))
		}
		if asked := n.requests(); len(asked) != 2 {
			t.Errorf("asked %v, want the asset before each step", asked)
		}

		sleepUntil(15, 0, 10)
		for _, frame := range []string{"M1", "M5", "M15", "M30"} {
			for _, tile := range []string{"", "&tile=1"} {
				if got := want(t, s, "GET", "/api/v1/instruments/alp-aapl/live?granularity="+frame+tile, "", "200"); !strings.Contains(got, `"close":501`) || strings.Contains(got, `"complete":false`) != (tile == "") {
					t.Errorf("%s%s: %.200s", frame, tile, got)
				}
			}
		}
		if got := want(t, s, "GET", "/api/v1/instruments/alp-aapl/price", "", "200"); !strings.Contains(got, `"mid":500.5`) {
			t.Errorf("price: %s", got)
		}
		if got := want(t, s, "GET", "/api/v1/desk", "", "200"); !strings.Contains(got, `"symbol":"ALP/AAPL"`) || !strings.Contains(got, `"market":"stocks"`) {
			t.Errorf("desk: %s", got)
		}
		var candles int
		if err := d.QueryRow(`SELECT count(*) FROM candles`).Scan(&candles); err != nil || candles != 0 {
			t.Errorf("%d stored bars, %v", candles, err)
		}

		rule := fmt.Sprintf(`{"version":1,"instrument":"ALP/AAPL","timeframe":"M5","conditions":[%s],"expiresAt":%q}`, closeBelow, time.Now().Add(24*time.Hour).Format(time.RFC3339Nano))
		for _, c := range []struct{ name, method, path, body, code, text string }{
			{"a watched pair in H1", "PATCH", "settings", `{"baseRevision":1,"watchers":"ALP/AAPL|H1"}`, "400 alpaca_timeframe", "Choose M1, M5, M15 or M30."},
			{"a bot in M1", "PATCH", "settings", `{"baseRevision":1,"bot":{"bots":{"ALP/AAPL|M1":{"enabled":true}}}}`, "409 market_without_signals", "choose M5, M15 or M30, or choose another instrument."},
			{"an agent", "POST", "agents", `{"id":"a","instrument":"ALP/AAPL","granularity":"M5","runtime":"llm"}`, "400", settings.ErrNoSignals.Error()},
			{"a prediction", "POST", "predict", `{"instrument":"ALP/AAPL","granularity":"M5"}`, "400", settings.ErrNoSignals.Error()},
			{"an alert rule", "POST", "alert-rules", rule, "400", settings.ErrNoSignals.Error()},
		} {
			if got := want(t, s, c.method, "/api/v1/"+c.path, c.body, c.code); !strings.Contains(got, c.text) {
				t.Errorf("%s: %s", c.name, got)
			}
		}
	})
}

func TestOnlyAnActiveStockOrFundIsStored(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	s := stockServer(d, n, io.Discard)
	with := func(old, new string) string { return "200 " + strings.Replace(appleAsset, old, new, 1) }
	for name, c := range map[string]struct{ asset, code string }{
		"unknown":                       {`404 {"message":"` + dataText + `"}`, "404 unknown_ticker"},
		"inactive":                      {with(`"active"`, `"inactive"`), "422 ticker_not_supported"},
		"a coin":                        {with("us_equity", "crypto"), "422 ticker_not_supported"},
		"over the counter":              {with("NASDAQ", "OTC"), "422 ticker_not_supported"},
		"an exchange of another form":   {with("NASDAQ", "NAS-1"), "502 alpaca_unreachable"},
		"another symbol":                {with(`"AAPL"`, `"MSFT"`), "502 alpaca_unreachable"},
		"an empty name":                 {with("Apple Inc. Common Stock", ""), "502 alpaca_unreachable"},
		"a name with control character": {with("Apple", `App\u0000le`), "502 alpaca_unreachable"},
	} {
		n.assets = map[string]string{"AAPL": c.asset}
		for _, confirm := range []bool{false, true} {
			want(t, s, "POST", addRoute, addBody("AAPL", confirm), c.code)
		}
		if got := storedFunds(t, d); got != "" {
			t.Errorf("%s stored %s", name, got)
		}
	}
	n.assets = map[string]string{"AAPL": with("Apple Inc. Common Stock", strings.Repeat("N", 120)+"X"), "VTI": "200 " + strings.NewReplacer("AAPL", "VTI", "Apple Inc. Common Stock", "Total Market ETF").Replace(appleAsset)}
	for _, ticker := range []string{"AAPL", "VTI"} {
		want(t, s, "POST", addRoute, addBody(ticker, true), "200")
	}
	if got := storedFunds(t, d); got != "ALP/AAPL alpaca AAPL stock "+strings.Repeat("N", 120)+" (AAPL, Alpaca, one exchange)|ALP/VTI alpaca VTI etf Total Market ETF (VTI, Alpaca, one exchange)" {
		t.Errorf("stored %s", got)
	}
}

func TestOnlyATickerReachesARequest(t *testing.T) {
	synctest.Test(t, onlyATicker) // no slow machine makes the window late
}

func onlyATicker(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	s := stockServer(d, n, io.Discard)
	bodies := []string{``, `{`, `{}`, `{"ticker":1}`, `{"ticker":"AAPL","pad":"` + strings.Repeat("a", 4<<10) + `"}`}
	for _, ticker := range []string{"", " ", "SPY,QQQ", "../orders", "BTC/USD", "SPY&feed=sip", "037833100", alpacaID, "GOOGLE"} {
		bodies = append(bodies, addBody(ticker, false), addBody(ticker, true))
	}
	for _, body := range bodies {
		want(t, s, "POST", addRoute, body, "400 invalid_ticker")
	}
	if asked := n.requests(); len(asked) != 0 || storedFunds(t, d) != "" {
		t.Fatalf("asked %v, stored %q", asked, storedFunds(t, d))
	}
	for _, ticker := range []string{"aapl", " BRK.B "} {
		want(t, s, "POST", addRoute, addBody(ticker, true), "200")
	}
	want(t, s, "GET", "/api/v1/instruments/alp-brkb/live?granularity=M5", "", "200")
	if got, asked := storedFunds(t, d), n.requests(); !strings.Contains(got, "ALP/BRKB alpaca BRK.B stock") ||
		!slices.Equal(asked, []string{"paper-api.alpaca.markets/v2/assets/AAPL", "paper-api.alpaca.markets/v2/assets/BRK.B", "data.alpaca.markets/v2/stocks/bars BRK.B", "data.alpaca.markets/v2/stocks/bars BRK.B"}) { // M5 and M1, and no price on a Saturday
		t.Errorf("stored %s, asked %v", got, asked)
	}
	for _, path := range []string{"/api/v1/sources/oanda/instruments", "/api/v1/sources/none/instruments"} {
		want(t, s, "POST", path, addBody("F", true), "404")
		want(t, s, "DELETE", path+"/F", "", "404")
	}
}

func TestEachRefusalNamesItsRecovery(t *testing.T) {
	for _, c := range []struct {
		name, ticker, asset, code, recovery string
		before                              func(t *testing.T, d *sql.DB)
		confirm                             []bool // nil is both
	}{
		{name: "form", ticker: dataText, code: "400 invalid_ticker", recovery: "Write it as Alpaca does, for example AAPL or BRK.B."},
		{name: "unknown", asset: "404 " + dataText, code: "404 unknown_ticker", recovery: "Check the spelling. Some tickers with a dot cannot be added."},
		{name: "not supported", asset: `200 {"class":"crypto","exchange":"` + dataText + `","symbol":"AAPL","name":"` + dataText + `","status":"active"}`,
			code: "422 ticker_not_supported", recovery: "Choose an active US stock or fund of an exchange."},
		{name: "exists", before: func(t *testing.T, d *sql.DB) { storedStock(t, d, "AAPL", "stock") }, confirm: []bool{false}, code: "409 instrument_exists", recovery: "This instrument exists already. Open it in the list."},
		{name: "taken", ticker: "ABCU", before: func(t *testing.T, d *sql.DB) { storedStock(t, d, "ABC.U", "stock") }, code: "409 symbol_taken", recovery: "The symbol of this ticker belongs to the instrument ABC.U. Remove that instrument first."},
		{name: "limit", before: func(t *testing.T, d *sql.DB) { storeStocks(t, d, 16) }, code: "409 instrument_limit", recovery: "SPY, QQQ, GLD and USO do not count, and 16 other instruments are added already, which is the limit. Remove one of them first."},
		{name: "no account", before: func(t *testing.T, d *sql.DB) {
			if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, map[string]any{settings.AlpacaKeyID: nil, settings.AlpacaSecret: nil, settings.AlpacaAccount: nil}, nil); err != nil {
				t.Fatal(err)
			}
		}, code: "409 alpaca_not_connected", recovery: "Connect a test account first."},
		{name: "key refused", asset: "401 " + dataText, code: "422 alpaca_key_refused", recovery: "Create a key in the test account."},
		{name: "too many requests", asset: "429 " + dataText, code: "502 alpaca_unreachable", recovery: "Try again later."},
		{name: "server error", asset: "500 " + dataText, code: "502 alpaca_unreachable", recovery: "Try again later."},
		{name: "no usable answer", asset: "200 " + dataText, code: "502 alpaca_unreachable", recovery: "Try again later."},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, n, log := testutil.DB(t), newStocks(), &lockedBuffer{}
			connectStocks(t, d)
			if c.before != nil {
				c.before(t, d)
			}
			if c.asset != "" {
				n.assets = map[string]string{"AAPL": c.asset}
			}
			s, before := stockServer(d, n, log), storedFunds(t, d)
			if c.confirm == nil {
				c.confirm = []bool{false, true}
			}
			for _, confirm := range c.confirm {
				if got := want(t, s, "POST", addRoute, addBody(cmp.Or(c.ticker, "AAPL"), confirm), c.code); !strings.Contains(got, c.recovery) {
					t.Errorf("no recovery in %s", got)
				}
			}
			if got := storedFunds(t, d); got != before {
				t.Errorf("stored %s, was %s", got, before)
			}
			hideMarks(t, "the log", log.String())
		})
	}
	if got := want(t, stockServer(testutil.DB(t), newStocks(), io.Discard), "DELETE", addRoute+"/GOOGLE", "", "400 invalid_ticker"); !strings.Contains(got, "for example AAPL or BRK.B.") {
		t.Errorf("removal: %s", got)
	}
}

func storeStocks(t *testing.T, d *sql.DB, n int) {
	t.Helper()
	for i := range n {
		storedStock(t, d, "T"+string(rune('A'+i)), "stock")
	}
}

func TestTheLimitOfAddedMarketsHoldsForTwoRequestsAtOnce(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	storeStocks(t, d, 15)
	s := stockServer(d, n, io.Discard)
	// both requests have passed the first look at the limit before one of them stores its market
	var both, done sync.WaitGroup
	both.Add(2)
	n.during = func() { both.Done(); both.Wait() }
	codes := make([]string, 2)
	for i, ticker := range []string{"AAPL", "MSFT"} {
		done.Go(func() { codes[i] = answer(send(s, "POST", addRoute, addBody(ticker, true))) })
	}
	done.Wait()
	n.during = nil
	if slices.Sort(codes); !slices.Equal(codes, []string{"200", "409 instrument_limit"}) || strings.Count(storedFunds(t, d), "ALP/") != 16 {
		t.Errorf("%q, stored %s", codes, storedFunds(t, d))
	}
	want(t, s, "POST", addRoute, addBody("F", false), "409 instrument_limit")
	want(t, s, "POST", addRoute, addBody("SPY", true), "200")
	want(t, s, "POST", "/api/v1/sources/alpaca/first-instruments", "", "200")
	if got := strings.Count(storedFunds(t, d), "ALP/"); got != 20 {
		t.Errorf("%d markets, want 20", got)
	}
	want(t, s, "DELETE", addRoute+"/TA", "", "200")
	want(t, s, "POST", addRoute, addBody("F", true), "200")
}

// pairStore is the store of a keeper in memory for watched pairs of a new source.
type pairStore struct {
	marketdata.Store // nil, because only the pairs of oanda need its other methods
	watchers         string
	bars             map[string][]marketdata.Candle
}

func (s pairStore) Settings(context.Context) (map[string]any, error) {
	return map[string]any{"watchers": s.watchers}, nil
}
func (pairStore) Pairs(context.Context) ([]string, error) { return nil, nil }
func (s pairStore) Newest(ctx context.Context, inst, gran string) (time.Time, bool, error) {
	last, err := s.Recent(ctx, inst, gran, 1)
	if len(last) == 0 {
		return time.Time{}, false, err
	}
	return last[0].Time, true, err
}
func (s pairStore) Recent(_ context.Context, inst, gran string, n int) ([]marketdata.Candle, error) {
	bars := s.bars[inst+"|"+gran]
	return bars[max(0, len(bars)-n):], nil
}
func (s pairStore) Upsert(_ context.Context, inst, gran string, rows []marketdata.Candle) (int, error) {
	bars := s.bars[inst+"|"+gran]
	for _, c := range rows {
		if len(bars) == 0 || c.Time.After(bars[len(bars)-1].Time) {
			bars = append(bars, c)
		}
	}
	s.bars[inst+"|"+gran] = bars
	return len(rows), nil
}

// The Desk polls each price every 2 seconds and each tile every 30 seconds. Here, the tile is asked with each price in the
// first two minutes and every 10 seconds after them. One page is open in another timeframe, and the keeper keeps the pair of
// each tile in M1, from several seconds of the minute on.
func TestTwentyAlpacaMarketsKeepTheRequestLimit(t *testing.T) {
	for _, second := range []int{4, 20, 50} {
		t.Run(fmt.Sprintf("from second %d on", second), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { twentyMarkets(t, second) })
		})
	}
}

func twentyMarkets(t *testing.T, second int) {
	n, log := newStocks(), slog.New(slog.DiscardHandler)
	source := marketdata.NewAlpacaSource(dataSourceKey, n, log)
	get := memoryServer(t, source)
	slugs := []string{"alp-spy", "alp-qqq", "alp-gld", "alp-uso"}
	for i := range 16 {
		slugs = append(slugs, "alp-t"+string(rune('a'+i)))
	}
	store := pairStore{bars: map[string][]marketdata.Candle{}}
	for _, slug := range slugs {
		store.watchers += strings.ToUpper(strings.Replace(slug, "-", "/", 1)) + "|M1,"
	}
	ctx, stop := context.WithCancel(t.Context())
	var sweeps sync.WaitGroup
	sleepUntil(15, 0, second) // the next window is due within the first minute
	sweeps.Go(func() {
		(&marketdata.Keeper{Store: store, Feeds: marketdata.NewFeeds(memoryInstruments(t), source), Log: log}).Run(ctx)
	})
	for poll := range 300 { // 10 minutes
		if code, body := get("alp-spy/live?granularity=M5"); code != 200 {
			t.Fatalf("the open page: %d %.200s", code, body)
		}
		paths := []string{"/price", "/live?granularity=M1&tile=1"}
		if poll >= 60 && poll%5 != 0 {
			paths = paths[:1]
		}
		for _, slug := range slugs {
			for _, path := range paths {
				if code, body := get(slug + path); code != 200 {
					t.Fatalf("%s%s: %d %.200s", slug, path, code, body)
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
	stop()
	sweeps.Wait()
	most := 0 // in any 60 seconds
	for i, first := range n.at {
		j := i
		for j < len(n.at) && n.at[j].Sub(first) < time.Minute {
			j++
		}
		most = max(most, j-i)
	}
	t.Logf("at most %d requests in a minute, %d in 10 minutes", most, len(n.at))
	if most >= 200 || most < 140 { // 20 markets with 6 prices and a request of the keeper each are the least
		t.Errorf("%d requests in a minute, want 140 to 199", most)
	}
	for pair, bars := range store.bars {
		if last := bars[len(bars)-1].Time; time.Since(last) > 3*time.Minute {
			t.Errorf("the newest bar of %s is from %s", pair, last)
		}
	}
	if len(store.bars) != 20 {
		t.Errorf("the keeper stored the bars of %d pairs, want 20", len(store.bars))
	}
}

func TestAFaultyStockLeavesTheSourceUsable(t *testing.T) {
	synctest.Test(t, faultyStock) // no slow machine makes the fault late
}

func faultyStock(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	storedStock(t, d, "AAPL", "stock")
	n.bad = map[string]int{"AAPL": 403}
	s := stockServer(d, n, io.Discard)
	want(t, s, "GET", "/api/v1/instruments/alp-aapl/live?granularity=M5", "", "503")
	if got := want(t, s, "GET", "/api/v1/sources", "", "200"); !strings.Contains(got, `"state":"ok"`) {
		t.Errorf("state: %s", got)
	}
	want(t, s, "POST", "/api/v1/sources/alpaca/first-instruments", "", "200")
	want(t, s, "POST", addRoute, addBody("F", true), "200")
}

func TestARemovedMarketIsGone(t *testing.T) {
	for _, connected := range []bool{true, false} {
		d, n := testutil.DB(t), newStocks()
		if connected {
			connectStocks(t, d)
		}
		if _, err := d.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI oil','commodity'), ('AAPL','Another source','stocks')`); err != nil {
			t.Fatal(err)
		}
		for _, ticker := range []string{"AAPL", "BRK.B", "F"} {
			storedStock(t, d, ticker, "stock")
		}
		storedStock(t, d, "SPY", "etf")
		s := stockServer(d, n, io.Discard)
		for ticker, slug := range map[string]string{"aapl": "alp-aapl", "SPY": "alp-spy", "BRK.B": "alp-brkb"} {
			first := want(t, s, "DELETE", addRoute+"/"+ticker, "", "200")
			if again := want(t, s, "DELETE", addRoute+"/"+ticker, "", "200"); again != first || strings.Contains(first, strings.ToUpper(ticker)) || !strings.Contains(first, `"ticker":"F"`) {
				t.Errorf("%s: %s, then %s", ticker, first, again)
			}
			for _, path := range []string{"", "/price", "/live?granularity=M5"} {
				want(t, s, "GET", "/api/v1/instruments/"+slug+path, "", "404")
			}
		}
		want(t, s, "DELETE", addRoute+"/WTICO%2FUSD", "", "400 invalid_ticker")
		var left string
		if err := d.QueryRow(`SELECT group_concat(symbol, ' ' ORDER BY symbol) FROM instruments WHERE symbol IN ('WTICO/USD', 'AAPL') OR source = 'alpaca'`).Scan(&left); err != nil || left != "AAPL ALP/F WTICO/USD" {
			t.Errorf("left %q, %v", left, err)
		}
		if asked := n.requests(); len(asked) != 0 {
			t.Errorf("asked %v", asked)
		}
	}
}

func TestASymbolThatIsUsedAgainShowsNothingOfTheOldMarket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, n := testutil.DB(t), newStocks()
		connectStocks(t, d)
		s := stockServer(d, n, io.Discard)
		const at = "/api/v1/instruments/alp-brkb/"
		sleepUntil(15, 0, 10)
		want(t, s, "POST", addRoute, addBody("BRK.B", true), "200")
		for _, path := range []string{"live?granularity=M5", "price"} {
			want(t, s, "GET", at+path, "", "200")
		}
		want(t, s, "POST", addRoute, addBody("BRKB", true), "409 symbol_taken")

		time.Sleep(11 * time.Second) // the next price is due
		n.delay = time.Second        // a price and a window of the old market still load during the removal
		var reads sync.WaitGroup
		for _, path := range []string{"live?granularity=M15&tile=1", "price"} { // a page would first wait for the price
			reads.Go(func() { send(s, "GET", at+path, "") })
		}
		synctest.Wait()
		want(t, s, "DELETE", addRoute+"/BRK.B", "", "200")
		reads.Wait()
		want(t, s, "POST", addRoute, addBody("BRKB", true), "200")
		for round := range 2 {
			for path, fresh := range map[string]string{"live?granularity=M5": `"close":21`, "live?granularity=M15": `"close":21`, "price": `"mid":20.5,"prevMid":null`} {
				w := send(s, "GET", at+path, "")
				if body := w.Body.String(); strings.Contains(body, "501") || strings.Contains(body, "500.5") || round == 1 && (w.Code != 200 || !strings.Contains(body, fresh)) {
					t.Errorf("round %d, %s: %d %.300s", round, path, w.Code, body)
				}
			}
			time.Sleep(6 * time.Second) // the old reads have ended, and the first new price is still kept
		}
		synctest.Wait()
		n.delay = 0
		time.Sleep(10 * time.Second) // a new price is due
		for _, frame := range []string{"M5", "M15"} {
			if got := want(t, s, "GET", at+"live?granularity="+frame, "", "200"); !strings.Contains(got, `"open":21,"high":21,"low":20.5,"close":20.5,"volume":0,"complete":false`) {
				t.Errorf("%s has no unfinished bar of the new market", frame)
			}
		}
	})
}

func TestEachListOfMarketsHoldsTheTicker(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	s := stockServer(d, n, io.Discard)
	const own, fund = `"symbol":"ALP/BRKB","name":"Apple Inc. Common Stock (BRK.B, Alpaca, one exchange)","ticker":"BRK.B"`, `"symbol":"ALP/GLD","name":"Apple Inc. Common Stock (GLD, Alpaca, one exchange)","ticker":"GLD"`
	want(t, s, "POST", addRoute, addBody("BRK.B", true), "200")
	// a first fund that was added by its ticker keeps its name and does not block the others
	for _, c := range [][3]string{{"POST", addRoute, addBody("GLD", true)}, {"POST", "/api/v1/sources/alpaca/first-instruments", ""}, {"GET", "/api/v1/sources", ""}, {"DELETE", addRoute + "/QQQ", ""}} {
		if got := want(t, s, c[0], c[1], c[2], "200"); !strings.Contains(got, own) || !strings.Contains(got, fund) {
			t.Errorf("%s %s: %s", c[0], c[1], got)
		}
	}
	if got := storedFunds(t, d); strings.Count(got, " etf ") != 3 || !strings.Contains(got, "ALP/GLD alpaca GLD etf Apple") {
		t.Errorf("stored %s", got)
	}
}

func TestAnExistingMarketOfAnotherKindStaysAsItIs(t *testing.T) {
	d, n := testutil.DB(t), newStocks()
	connectStocks(t, d)
	storedStock(t, d, "AAPL", "etf")
	s := stockServer(d, n, io.Discard)
	want(t, s, "POST", addRoute, addBody("AAPL", false), "409 instrument_exists")
	want(t, s, "POST", addRoute, addBody("AAPL", true), "200")
	if got := storedFunds(t, d); got != "ALP/AAPL alpaca AAPL etf Stored AAPL" {
		t.Errorf("stored %s", got)
	}
	// the transaction finds it as well, when another request stored it after the first look
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error { return marketdata.AddAlpacaMarket(t.Context(), tx, "AAPL", "Apple") }); err != nil {
		t.Error(err)
	}
}

func TestTheNamesRouteAnswersAtOnceAndKeepsItsListInMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const names = "/api/v1/sources/alpaca/names?q="
		d, n := testutil.DB(t), newStocks()
		s := stockServer(d, n, io.Discard)
		if got := want(t, s, "GET", names+"apple", "", "409 alpaca_not_connected"); !strings.Contains(got, "Connect a test account first.") || n.requests() != nil {
			t.Errorf("without an account: %s, asked %v", got, n.requests())
		}
		connectStocks(t, d)
		for _, text := range []string{"", "%20", strings.Repeat("a", 61)} {
			if got := want(t, s, "GET", names+text, "", "400 invalid_query"); !strings.Contains(got, "Type 1 to 60 characters.") || n.requests() != nil {
				t.Errorf("%q: %s, asked %v", text, got, n.requests())
			}
		}
		held := make(chan struct{})
		n.assets, n.during = map[string]string{"/v2/assets": "200 [" + appleAsset + "]"}, func() { <-held }
		const loading, ready = `{"state":"loading","matches":[]}`, `{"state":"ready","matches":[{"ticker":"AAPL","name":"Apple Inc. Common Stock","exchange":"NASDAQ"}],"loadedAt":`
		// the browser that starts the load is gone before the list is there
		ctx, leave := context.WithCancel(t.Context())
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "http://localhost"+names+"apple", nil))
		synctest.Wait()
		if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != loading || len(n.requests()) != 1 {
			t.Errorf("the first search: %d %s, asked %v", w.Code, got, n.requests())
		}
		leave()
		if got := want(t, s, "GET", names+strings.Repeat("a", 60), "", "200"); got != loading {
			t.Errorf("during the load: %s", got)
		}
		synctest.Wait()
		close(held)
		synctest.Wait()
		if got := want(t, s, "GET", names+"apple", "", "200"); !strings.HasPrefix(got, ready) || len(n.requests()) != 1 {
			t.Errorf("after the load: %s, asked %v", got, n.requests())
		}
		if storedFunds(t, d) != "" {
			t.Errorf("a search stored %s", storedFunds(t, d))
		}
		// the program starts again on the same data
		again := stockServer(d, n, io.Discard)
		if got := want(t, again, "GET", names+"apple", "", "200"); got != loading {
			t.Errorf("after a new start: %s", got)
		}
		synctest.Wait()
		if got := want(t, again, "GET", names+"apple", "", "200"); !strings.HasPrefix(got, ready) || len(n.requests()) != 2 {
			t.Errorf("after the second load: %s, asked %v", got, n.requests())
		}
	})
}

func TestACrashLeavesTheWholeMarketOrNone(t *testing.T) {
	d, n, stop := testutil.DB(t), newStocks(), errors.New("stop")
	connectStocks(t, d)
	crash := func(change func(*sql.Tx) error, left string) {
		t.Helper()
		err := db.Write(t.Context(), d, func(tx *sql.Tx) error {
			if err := change(tx); err != nil {
				t.Error(err)
			}
			return stop
		})
		if got := storedFunds(t, d); err != stop || got != left {
			t.Errorf("after a stop: %v, stored %q, want %q", err, got, left)
		}
	}
	twice := func(method, path, body string) {
		t.Helper()
		// the second one goes to a program that started again
		if first, again := want(t, stockServer(d, n, io.Discard), method, path, body, "200"), want(t, stockServer(d, n, io.Discard), method, path, body, "200"); first != again {
			t.Errorf("%s: %s, then %s", method, first, again)
		}
	}
	crash(func(tx *sql.Tx) error {
		return marketdata.AddAlpacaMarket(t.Context(), tx, "AAPL", "Apple Inc. Common Stock")
	}, "")
	twice("POST", addRoute, addBody("AAPL", true))
	crash(func(tx *sql.Tx) error { return marketdata.RemoveAlpacaMarket(t.Context(), tx, "AAPL") }, appleStored)
	twice("DELETE", addRoute+"/AAPL", "")
	if got := storedFunds(t, d); got != "" {
		t.Errorf("stored %s", got)
	}
}
