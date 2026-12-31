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
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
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
		row, known         bool // the symbol has a row; the program has its source
		price, page, fresh int  // the status of the price route, and of the live route without and with fresh bars
	}{
		{"a market of today", "XAU/USD", true, true, 502, 503, 200},
		{"a fund", "ALP/SPY", true, true, 200, 200, 200},
		{"a fund of an unknown source", "ALP/SPY", true, false, 502, 503, 200},
		{"no row", "ALP/NONE", false, true, 404, 404, 404},
		{"no row in small letters", "alp/none", false, true, 404, 404, 404},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := queue.NewDB(testutil.DB(t))
			switch {
			case c.row && c.symbol == spy.Symbol:
				addInstrument(t, st.DB, spy)
			case c.row:
				if _, err := st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES (?,'Gold','metals')`, c.symbol); err != nil {
					t.Fatal(err)
				}
			}
			seedAccount(t, st)
			if _, err := marketdata.Upsert(t.Context(), st.DB, c.symbol, "M5", closedBars(500, 5*time.Minute, 300, testNow().Add(-6*time.Minute))); err != nil {
				t.Fatal(err)
			}
			if _, _, err := settings.Write(t.Context(), st.DB, settings.FromAPI, map[string]any{"watchers": c.symbol + "|M30"}, nil); err != nil {
				t.Fatal(err)
			}
			var oanda atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				oanda.Add(1)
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
			priceText := ""
			switch {
			case c.price == 200:
				priceText = `"instrument":"ALP/SPY"`
			case !c.known:
				priceText = advice
			}
			for name, read := range map[string]func(*Server, *marketdata.Feeds){
				"market page": route("/live?granularity=M15", c.page, ""),
				"desk tile":   route("/live?granularity=M30&tile=1", c.page, ""),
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
				if n := oanda.Load(); (n > 0) != (c.symbol == "XAU/USD") {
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
