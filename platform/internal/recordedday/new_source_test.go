package recordedday

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const fund = "ALP/SPY"

// fundSource is a test source of the fund with the behavior mode: answers, hangs or fails. It counts its calls.
type fundSource struct {
	mode  string
	now   func() time.Time
	calls atomic.Int32
}

func (s *fundSource) Info() marketdata.SourceInfo {
	return marketdata.SourceInfo{ID: marketdata.SourceAlpaca, Name: "Test", Prefix: "ALP"}
}
func (*fundSource) Delay(string) (time.Duration, bool) { return 0, true }

func (s *fundSource) Bars(ctx context.Context, _ marketdata.Instrument, gran string, count int, from time.Time) ([]marketdata.Candle, error) {
	s.calls.Add(1)
	switch s.mode {
	case "hangs":
		ctx, cancel := context.WithTimeout(ctx, time.Millisecond) // short, so the day stays fast
		defer cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	case "fails":
		return nil, errors.New("the source is down")
	}
	bar, err := domain.GranularityDuration(gran)
	if err != nil {
		return nil, err
	}
	now, step := int(s.now().Sub(dayStart)/time.Minute), int(bar/time.Minute)
	market := dayMarket{base: 50000, slope: 30, period: 60, shift: 10}
	var rows []string
	for m := now - mod(now, step); len(rows) < count && !dayStart.Add(time.Duration(m)*time.Minute).Before(from); m -= step {
		rows = append(rows, market.bar(m, step, m+step <= now))
	}
	slices.Reverse(rows)
	return marketdata.ParseCandles([]byte(`{"candles":[` + strings.Join(rows, ",") + `]}`))
}

func (s *fundSource) Quote(context.Context, marketdata.Instrument) (marketdata.Price, error) {
	s.calls.Add(1)
	return marketdata.Price{}, errors.New("no quote")
}

func addFund(t *testing.T, d *sql.DB) {
	t.Helper()
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error {
		return marketdata.AddInstrument(t.Context(), tx, marketdata.Instrument{Symbol: fund, Name: "S&P 500 fund (SPY, Test)",
			Market: "funds", Source: marketdata.SourceAlpaca, ProviderSymbol: "SPY", Kind: "etf"})
	}); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, d *sql.DB, origin settings.Origin, patch map[string]any) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), d, origin, patch, nil); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, d *sql.DB, q string, args ...any) (n int) {
	t.Helper()
	if err := d.QueryRowContext(t.Context(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The keeper also fetches a watched fund of another source. The markets of oanda keep the result of the day.
func TestRecordedDayWithAWatchedFund(t *testing.T) {
	for _, mode := range []string{"answers", "hangs", "fails"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			source := &fundSource{mode: mode}
			var store *sql.DB
			checkRecordedDay(t, func(t *testing.T, d *sql.DB, url string, now func() time.Time, log *slog.Logger, health *marketdata.FeedHealth) *marketdata.Keeper {
				store, source.now = d, now
				addFund(t, d)
				testutil.StoreSettings(t, d, map[string]any{"watchers": "WTICO/USD|M1,WTICO/USD|M5,XAU/USD|M5," + fund + "|M5"})
				k := oandaKeeper(t, d, url, now, log, health)
				k.Feeds = marketdata.NewFeeds(d, marketdata.Oanda{Client: &http.Client{Timeout: 25 * time.Second}, CandlesURL: url}, source)
				return k
			})
			if n := source.calls.Load(); n < 10 {
				t.Errorf("the keeper asked the source of the fund %d times", n)
			}
			if n := count(t, store, `SELECT count(*) FROM candles WHERE instrument=?`, fund); (n > 0) != (mode == "answers") {
				t.Errorf("%d stored bars of the fund", n)
			}
		})
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A hidden instrument with stored bars gets no request and changes nothing for the others.
func TestRecordedDayWithAHiddenInstrument(t *testing.T) {
	t.Parallel()
	const silver = "XAG/USD"
	var asked atomic.Int32
	var store *sql.DB
	checkRecordedDay(t, func(t *testing.T, d *sql.DB, url string, now func() time.Time, log *slog.Logger, health *marketdata.FeedHealth) *marketdata.Keeper {
		store = d
		if _, err := d.ExecContext(t.Context(), `INSERT INTO instruments (symbol, name, market) VALUES (?,'Silver','metals')`, silver); err != nil {
			t.Fatal(err)
		}
		if _, err := marketdata.Upsert(t.Context(), d, silver, "M5", []marketdata.Candle{{Time: dayStart.Add(-time.Hour), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}}); err != nil {
			t.Fatal(err)
		}
		write(t, d, settings.FromAPI, map[string]any{settings.OandaHidden: []any{silver}})
		k := oandaKeeper(t, d, url, now, log, health)
		k.Feeds = marketdata.NewFeeds(d, marketdata.Oanda{CandlesURL: url, Client: &http.Client{Timeout: 25 * time.Second, Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("instrument") == silver {
				asked.Add(1)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}})
		return k
	})
	if n := count(t, store, `SELECT count(*) FROM candles WHERE instrument=?`, silver); n != 1 || asked.Load() != 0 {
		t.Errorf("%d requests and %d stored bars of the hidden instrument, want 0 and 1", asked.Load(), n)
	}
}

// The keeper stores the bars of a watched fund with a bot, and the steps of oanda, a bot, an agent and a prediction never
// start on them.
func TestAWatchedFundStartsNoStepOfOanda(t *testing.T) {
	t.Parallel()
	ctx, d, log := t.Context(), testutil.DB(t), slog.New(slog.DiscardHandler)
	addFund(t, d)
	if err := ledger.Seed(ctx, d, 1000, dayStart); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES ('trend',1,'rules','test',?,true,false,false)`, db.TS(dayStart)); err != nil {
		t.Fatal(err)
	}
	testutil.StoreSettings(t, d, map[string]any{"watchers": fund + "|M5", "predictionEnabled": "1", "TYPESAFE_API_KEY": "test-key",
		"bot": map[string]any{"bots": map[string]any{fund + "|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}})
	write(t, d, settings.FromOperator, map[string]any{settings.BotModelCalls: true})

	source, health := &fundSource{mode: "answers", now: time.Now}, &marketdata.FeedHealth{}
	feeds := marketdata.NewFeeds(d, source)
	keeper := &marketdata.Keeper{Store: marketdata.PGStore{DB: d}, Feeds: feeds, Log: log, Health: health}
	var filterCalls, modelCalls atomic.Int32
	judge := func(context.Context, string, string, []marketdata.Candle) (alert.FlipDecision, error) {
		filterCalls.Add(1)
		return alert.FlipDecision{}, nil
	}
	trader := runtime.NewLLM(runtime.LLMConfig{BaseURL: "http://model.test/v1", APIKey: "test-key", Model: "m", Record: api.RecordSpend(d)})
	trader.GW.(*runtime.Gateway).HTTP = &http.Client{Transport: fakeModel(func() string {
		modelCalls.Add(1)
		return `{"action":"hold","reasoning":"none"}`
	})}
	st := queue.NewDB(d)
	if err := st.UpsertAgent(ctx, queue.Agent{ID: "fund", Name: "Fund", Instrument: fund, Granularity: "M5", Runtime: "llm", AllowedTools: []string{}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(5 * time.Minute)
	cycle := scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5), Start: start, End: start.Add(5 * time.Minute), At: time.Now()}
	for range 3 {
		if err := keeper.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		for _, h := range []scheduler.Hook{alert.FlipHook(d, log, &alert.Notify{Judge: judge, Location: time.UTC}),
			api.BotHook(st, trader, log, new(sync.Map), filepath.Join(t.TempDir(), "none.json"), time.Minute, nil)} {
			if err := h.Run(ctx, cycle); err != nil {
				t.Fatalf("%s: %v", h.Name, err)
			}
		}
	}

	if snap := health.Load(); snap == nil || len(snap.Failing) != 0 || len(snap.Stale) != 0 {
		t.Errorf("the keeper reports %+v", snap)
	}
	complete := func(context.Context, []map[string]any) (string, error) {
		modelCalls.Add(1)
		return "{}", nil
	}
	handler := api.New(api.Config{Feeds: feeds, FeedHealth: health, IngestToken: "ingest", Complete: complete}, st, log).Handler()
	request := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "http://localhost/api/v1/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer ingest")
		handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, c := range [][2]string{
		{"runs", `{"agentId":"fund","source":"engine"}`},
		{"runs", `{"agentId":"fund","source":"demo"}`},
		{"agents", `{"id":"other","instrument":"ALP/SPY","granularity":"M5","runtime":"llm"}`},
		{"events", `{"idempotencyKey":"k","instrument":"ALP/SPY","granularity":"M5","event":"flip","payload":{"close":1}}`},
		{"predict", `{"instrument":"ALP/SPY","granularity":"M5"}`},
	} {
		if code, body := request("POST", c[0], c[1]); code != http.StatusBadRequest || !strings.Contains(body, settings.ErrNoSignals.Error()) {
			t.Errorf("%s %s: %d %s", c[0], c[1], code, body)
		}
	}
	for path, want := range map[string]int{"recheck": http.StatusNotFound, "strategies/autogrill": http.StatusUnprocessableEntity} {
		if code, body := request("POST", path, `{"instrument":"ALP/SPY","granularity":"M5","tz":"UTC"}`); code != want {
			t.Errorf("%s: %d %s, want %d", path, code, body, want)
		}
	}
	if code, body := request("GET", "instruments/alp-spy/news", ""); code != http.StatusOK {
		t.Errorf("news: %d %s", code, body)
	}
	if code, body := request("GET", "health", ""); code != http.StatusOK || strings.Contains(body, "feed_unreachable") || strings.Contains(body, "feed_age") {
		t.Errorf("health: %d %s", code, body)
	}
	if filterCalls.Load() != 0 || modelCalls.Load() != 0 {
		t.Errorf("%d filter calls, %d model calls", filterCalls.Load(), modelCalls.Load())
	}
	if n := count(t, d, `SELECT count(*) FROM candles`); n < marketdata.SignalWindow {
		t.Errorf("%d stored bars, too few for a flip", n)
	}
	for _, table := range []string{"signals", "alert_deliveries", "snapshots", "runs", "predictions", "ledger_positions", "model_spend"} {
		if n := count(t, d, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%d rows in %s", n, table)
		}
	}
}
