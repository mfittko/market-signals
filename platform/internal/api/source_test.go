package api

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// fundFeed is a test source that answers only the fund SPY and counts its calls.
type fundFeed struct{ calls atomic.Int32 }

func (*fundFeed) Info() marketdata.SourceInfo {
	return marketdata.SourceInfo{ID: marketdata.SourceAlpaca, Name: "Test", Prefix: "ALP"}
}
func (*fundFeed) Delay(string) (time.Duration, bool) { return 0, true }

func (f *fundFeed) Bars(_ context.Context, in marketdata.Instrument, gran string, _ int, _ time.Time) ([]marketdata.Candle, error) {
	f.calls.Add(1)
	step, err := domain.GranularityDuration(gran)
	if err != nil || in.ProviderSymbol != "SPY" || in.Kind != "etf" {
		return nil, io.ErrUnexpectedEOF
	}
	return closedBars(500, step, 20, fundOpen.Add(-step)), nil
}

// fundOpen is a time in the session of a fund, and the start of a bar of each of its timeframes.
var fundOpen = time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC)

func (f *fundFeed) Quote(_ context.Context, in marketdata.Instrument) (marketdata.Price, error) {
	f.calls.Add(1)
	return marketdata.Price{OK: true, Instrument: in.ProviderSymbol, Mid: 500, Time: fundOpen.Format(time.RFC3339)}, nil
}

func addInstrument(t *testing.T, d *sql.DB, in marketdata.Instrument) {
	t.Helper()
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error { return marketdata.AddInstrument(t.Context(), tx, in) }); err != nil {
		t.Fatal(err)
	}
}

var spy = marketdata.Instrument{Symbol: "ALP/SPY", Name: "S&P 500 fund (SPY, Test)", Market: "funds", Source: marketdata.SourceAlpaca, ProviderSymbol: "SPY", Kind: "etf"}

// Every reader of prices asks the source of the instrument. A symbol with a reserved prefix never reaches oanda.
func TestEveryReaderAsksOnlyTheSourceOfTheInstrument(t *testing.T) {
	const advice = "remove the pair from the watched pairs"
	for _, c := range []struct {
		name, symbol       string
		row, known         bool   // the symbol has a row; the program has its source
		price, page, fresh int    // the status of the price route, and of the live route without and with fresh bars
		off                string // the setting that stops the prices of oanda
	}{
		{"a market of today", "XAU/USD", true, true, 502, 503, 200, ""},
		{"a hidden instrument", "XAU/USD", true, true, 502, 503, 200, "oandaHidden"},
		{"an instrument of a switched off OANDA", "XAU/USD", true, true, 502, 503, 200, "oandaOff"},
		{"a fund", "ALP/SPY", true, true, 200, 200, 200, ""},
		{"a fund while OANDA is off", "ALP/SPY", true, true, 200, 200, 200, "oandaOff"},
		{"a fund of an unknown source", "ALP/SPY", true, false, 502, 503, 200, ""},
		{"no row", "ALP/NONE", false, true, 404, 404, 404, ""},
		{"no row in small letters", "alp/none", false, true, 404, 404, 404, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := queue.NewDB(testutil.DB(t))
			if c.symbol == spy.Symbol {
				addInstrument(t, st.DB, spy)
			} else if _, err := st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES (?,'Gold','metals')`, c.symbol); err != nil {
				t.Fatal(err)
			}
			seedAccount(t, st)
			if n, err := marketdata.Upsert(t.Context(), st.DB, c.symbol, "M5", closedBars(500, 5*time.Minute, 300, testNow().Add(-6*time.Minute))); err != nil || n != 300 {
				t.Fatal(n, err)
			}
			if !c.row { // an older store can still hold the bars of a removed instrument
				if _, err := st.DB.Exec(`DELETE FROM instruments WHERE symbol=?`, c.symbol); err != nil {
					t.Fatal(err)
				}
			}
			switch c.off {
			case "":
				testutil.StoreSettings(t, st.DB, map[string]any{"watchers": c.symbol + "|M30"})
			case "oandaHidden": // a watched pair is a use
				testutil.StoreSettings(t, st.DB, map[string]any{"watchers": "BCO/USD|M5", c.off: []any{c.symbol}})
			default:
				testutil.StoreSettings(t, st.DB, map[string]any{"watchers": c.symbol + "|M30", c.off: true})
			}
			var oanda atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("instrument") != "BCO/USD" {
					oanda.Add(1)
				}
				io.WriteString(w, `{}`) // no bars and no quote
			}))
			defer up.Close()

			route := func(query string, want int, text string) func(*Server, *marketdata.Feeds) {
				return func(s *Server, _ *marketdata.Feeds) {
					w := httptest.NewRecorder()
					slug := strings.ReplaceAll(strings.ToLower(c.symbol), "/", "-")
					s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/instruments/"+slug+query, nil))
					if w.Code != want || !strings.Contains(w.Body.String(), text) {
						t.Errorf("%s: %d %.200s, want %d with %q", query, w.Code, w.Body, want, text)
					}
				}
			}
			priceText, pageText := "", ""
			switch {
			case c.off != "" && c.symbol == "XAU/USD":
				priceText, pageText = `"code":"prices_off"`, `"code":"prices_off"`
			case c.price == 200:
				priceText = `"instrument":"ALP/SPY"`
			case !c.known:
				priceText = advice
			}
			for name, read := range map[string]func(*Server, *marketdata.Feeds){
				"market page": route("/live?granularity=M15", c.page, pageText),
				"desk tile":   route("/live?granularity=M30&tile=1", c.page, pageText),
				"forming bar": route("/live?granularity=M5", c.fresh, ""),
				"price":       route("/price", c.price, priceText),
				"prediction": func(s *Server, _ *marketdata.Feeds) {
					if cs, err := s.predictionCandles(t.Context(), c.symbol, "M5"); err != nil || len(cs) < 300 {
						t.Errorf("prediction: %d bars, %v", len(cs), err)
					}
				},
				"agent snapshot": func(s *Server, _ *marketdata.Feeds) {
					if _, err := s.operatorSnapshot(t.Context(), queue.Agent{ID: "a", Instrument: c.symbol, Granularity: "M5"}); err != nil {
						t.Errorf("snapshot: %v", err)
					}
				},
				"keeper": func(_ *Server, feeds *marketdata.Feeds) {
					var log bytes.Buffer
					health := &marketdata.FeedHealth{}
					k := &marketdata.Keeper{Store: marketdata.PGStore{DB: st.DB}, Feeds: feeds, Log: slog.New(slog.NewTextHandler(&log, nil)),
						Pause: time.Nanosecond, Health: health, NewSources: true}
					if err := k.Tick(t.Context()); err != nil {
						t.Fatal(err)
					}
					refused := !c.row || !c.known
					if failing := slices.Contains(health.Load().Failing, c.symbol+"|M5"); failing != refused || strings.Contains(log.String(), advice) != refused {
						t.Errorf("keeper: failing %q, log %s", health.Load().Failing, &log)
					}
				},
			} {
				// a new server and a new set per reader, so no cache hides a request
				fund := &fundFeed{}
				sources := []marketdata.Source{marketdata.Oanda{Client: up.Client(), CandlesURL: up.URL, PricingURL: up.URL}}
				if c.known {
					sources = append(sources, fund)
				}
				feeds := marketdata.NewFeeds(st.DB, sources...)
				oanda.Store(0)
				s := New(Config{Feeds: feeds}, st, slog.New(slog.DiscardHandler))
				s.windows.now = func() time.Time { return fundOpen.Add(tileDelay) }
				s.prices.Now = s.windows.now
				read(s, feeds)
				if n := oanda.Load(); (n > 0) != (c.symbol == "XAU/USD" && c.off == "") {
					t.Errorf("%s: %d requests to oanda", name, n)
				}
				forming := name == "forming bar" || name == "prediction" // only oanda has one
				if n := fund.calls.Load(); (n > 0) != (c.symbol == spy.Symbol && c.known && !forming) {
					t.Errorf("%s: %d requests to the source of the fund", name, n)
				}
			}
		})
	}
}

// priceFund is a test source with M5 bars that all close at price.
type priceFund struct {
	fundFeed
	now   time.Time
	price float64
	froms []time.Time // the first bar of each request
}

func (f *priceFund) Bars(_ context.Context, _ marketdata.Instrument, _ string, _ int, from time.Time) (out []marketdata.Candle, _ error) {
	f.froms = append(f.froms, from)
	for at := from; !at.After(f.now); at = at.Add(5 * time.Minute) {
		out = append(out, marketdata.Candle{Time: at, Open: f.price, High: f.price, Low: f.price, Close: f.price})
	}
	return out, nil
}

func TestALateCorrectionOfAFundKeepsItsFlipAndItsTrade(t *testing.T) {
	st, ctx := queue.NewDB(testutil.DB(t)), t.Context()
	addInstrument(t, st.DB, spy)
	seedAccount(t, st)
	testutil.StoreSettings(t, st.DB, map[string]any{"watchers": spy.Symbol + "|M5"})
	source := &priceFund{now: time.Date(2026, 12, 15, 21, 0, 5, 0, time.UTC), price: 500}
	k := &marketdata.Keeper{Store: marketdata.PGStore{DB: st.DB}, Feeds: marketdata.NewFeeds(st.DB, source), Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return source.now }, NewSources: true}
	read := func(q string) (out string) {
		t.Helper()
		if err := st.DB.QueryRowContext(ctx, q).Scan(&out); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return out
	}
	step := func(want string) {
		t.Helper()
		if err := k.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if got := read(`SELECT json_group_array(DISTINCT close) FROM (SELECT close FROM candles WHERE instrument='ALP/SPY' ORDER BY time DESC LIMIT 3)`); got != want {
			t.Errorf("the last bars close at %s, want %s", got, want)
		}
	}
	step(`[500.0]`)
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO signals (instrument,granularity,time,kind,signal,price,verdict,notified)
		VALUES ('ALP/SPY','M5','2026-12-15T20:55:00.000000Z','supertrend-flip','buy',500,'alert',1)`); err != nil {
		t.Fatal(err)
	}
	id, err := ledger.Open(ctx, st.DB, "open", ledger.OpenInput{Instrument: spy.Symbol, Side: "long", Notional: 100, Price: 500, Leverage: 1, Stop: 490}, source.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(ctx, st.DB, "close", id, 500, "exit", source.now); err != nil {
		t.Fatal(err)
	}
	booked := func() string {
		return read(`SELECT json_group_array(json_array(time, signal, price, verdict, notified)) FROM signals`) +
			read(`SELECT json_group_array(json_array(entry_price, stop, units)) FROM ledger_positions`) +
			read(`SELECT json_group_array(json_array(close_time, close_price, close_reason, realized)) FROM ledger_trades`)
	}
	before := booked()
	source.now, source.price = source.now.Add(15*time.Minute), 510
	step(`[510.0]`)
	if after := booked(); after != before {
		t.Errorf("the correction changed the flip or the trade:\n%s\n%s", before, after)
	}
}

func TestANewKeeperOnTheSameDatabaseAsksForAFundOnce(t *testing.T) {
	for name, c := range map[string]struct{ now, newest time.Time }{
		"by day":   {time.Date(2026, 12, 15, 16, 2, 5, 0, time.UTC), time.Date(2026, 12, 15, 15, 55, 0, 0, time.UTC)},
		"by night": {time.Date(2026, 12, 16, 3, 0, 5, 0, time.UTC), time.Date(2026, 12, 15, 20, 55, 0, 0, time.UTC)},
	} {
		t.Run(name, func(t *testing.T) {
			d, ctx := testutil.DB(t), t.Context()
			addInstrument(t, d, spy)
			testutil.StoreSettings(t, d, map[string]any{"watchers": spy.Symbol + "|M5"})
			source := &priceFund{now: c.now, price: 500}
			store := marketdata.PGStore{DB: d}
			// run ticks a new keeper n times, one minute apart, and returns the stored bars
			run := func(n int) (bars string) {
				t.Helper()
				k := &marketdata.Keeper{Store: store, Feeds: marketdata.NewFeeds(d, source), Log: slog.New(slog.DiscardHandler),
					Now: func() time.Time { return source.now }, NewSources: true}
				for range n {
					if err := k.Tick(ctx); err != nil {
						t.Fatal(err)
					}
					source.now = source.now.Add(time.Minute)
				}
				if err := d.QueryRowContext(ctx, `SELECT json_group_array(json_array(granularity, time, open, high, low, close))
					FROM (SELECT * FROM candles WHERE instrument='ALP/SPY' ORDER BY granularity, time)`).Scan(&bars); err != nil {
					t.Fatal(err)
				}
				return bars
			}
			before := run(1)
			if newest, ok, err := store.Newest(ctx, spy.Symbol, "M5"); err != nil || !ok || !newest.Equal(c.newest) {
				t.Fatalf("the newest stored bar is %s, %t, %v, want %s", newest, ok, err, c.newest)
			}
			source.froms = nil
			after := run(2)
			// a request from two bars before the newest one proves that the new keeper read it from the database
			if len(source.froms) != 1 || !source.froms[0].Equal(c.newest.Add(-10*time.Minute)) {
				t.Errorf("the new keeper asked from %v, want one request from two bars before %s", source.froms, c.newest)
			}
			if after != before {
				t.Errorf("the new keeper changed the stored bars:\n%s\n%s", before, after)
			}
		})
	}
}

func TestEachNewSymbolOpensItsPage(t *testing.T) {
	st, s := offlineServer(t)
	for _, ticker := range []string{"BRK.B", "F", "BTC/USD"} {
		symbol := marketdata.NewSymbol(marketdata.SourceAlpaca, ticker)
		addInstrument(t, st.DB, marketdata.Instrument{Symbol: symbol, Name: ticker, Market: "stocks", Source: marketdata.SourceAlpaca, ProviderSymbol: ticker, Kind: "stock"})
		slug := strings.Replace(strings.ToLower(symbol), "/", "-", 1) // as slugOf of the console
		if got, ok := s.symbolForSlug(t.Context(), slug); !ok || got != symbol {
			t.Errorf("%s opens %q, want %q", slug, got, symbol)
		}
	}
}
