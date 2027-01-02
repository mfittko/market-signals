package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/news"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

func TestNewsQueriesPathLoadsFromPlatform(t *testing.T) {
	// the api runs in platform/ and this test in platform/cmd/api
	if q, err := news.LoadQueries(filepath.Join("../..", newsQueries)); err != nil || len(q) == 0 {
		t.Fatalf("queries %v: %v", q, err)
	}
}

const spy = "ALP/SPY"

// barSource is a test source with every M5 bar until now. It counts its requests.
type barSource struct {
	id    string
	now   time.Time
	calls int
	price func(at time.Time) float64 // 0 is no bar
}

func (s *barSource) Info() marketdata.SourceInfo { return marketdata.SourceInfo{ID: s.id} }

func (*barSource) Delay(string) (time.Duration, bool) { return 0, true }

func (s *barSource) Bars(_ context.Context, _ marketdata.Instrument, _ string, _ int, from time.Time) (out []marketdata.Candle, _ error) {
	s.calls++
	if from.IsZero() { // a request to oanda
		from = s.now.Truncate(5 * time.Minute).Add(-time.Hour)
	}
	for at := from.UTC(); !at.After(s.now); at = at.Add(5 * time.Minute) {
		if p := s.price(at); p > 0 {
			out = append(out, marketdata.Candle{Time: at, Open: p, High: p, Low: p, Close: p, Complete: !at.Add(5 * time.Minute).After(s.now)})
		}
	}
	return out, nil
}

func (*barSource) Quote(context.Context, marketdata.Instrument) (marketdata.Price, error) {
	return marketdata.Price{}, errors.New("no quote")
}

// sourceStore is a store with the fund spy, a paper account and these watched pairs.
func sourceStore(t *testing.T, watchers string) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error {
		return marketdata.AddInstrument(t.Context(), tx, marketdata.Instrument{Symbol: spy, Name: "S&P 500 fund (SPY, Test)",
			Market: "funds", Source: marketdata.SourceAlpaca, ProviderSymbol: "SPY", Kind: "etf"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Seed(t.Context(), d, 1000, flipStart); err != nil {
		t.Fatal(err)
	}
	testutil.StoreSettings(t, d, map[string]any{"watchers": watchers})
	return d
}

// sourceKeeper is the keeper of the program with the clock of source, and the config that it shares with health.
func sourceKeeper(d *sql.DB, now func() time.Time, sources ...marketdata.Source) (*marketdata.Keeper, api.Config) {
	cfg := api.Config{Feeds: marketdata.NewFeeds(d, sources...), FeedHealth: &marketdata.FeedHealth{}}
	k := candleKeeper(d, cfg, slog.New(slog.DiscardHandler))
	k.Now, k.Pause = now, time.Nanosecond
	return k, cfg
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.DateTime, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func countRows(t *testing.T, d *sql.DB, q string) (n int) {
	t.Helper()
	if err := d.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheProgramStoresAPairOfANewSourceOnlyWhileItIsWatched(t *testing.T) {
	d := sourceStore(t, spy+"|M5")
	fund := &barSource{id: marketdata.SourceAlpaca, price: func(time.Time) float64 { return 100 }}
	k, _ := sourceKeeper(d, func() time.Time { return fund.now }, fund)
	tick := func(now, watchers string, calls, bars int) {
		t.Helper()
		testutil.StoreSettings(t, d, map[string]any{"watchers": watchers})
		fund.now = at(t, now)
		if err := k.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, d, `SELECT count(*) FROM candles WHERE instrument='ALP/SPY'`); n != bars || fund.calls != calls {
			t.Errorf("%s: %d stored bars after %d requests, want %d after %d", now, n, fund.calls, bars, calls)
		}
	}
	tick("2026-12-15 16:00:05", spy+"|M5", 1, 1500)
	tick("2026-12-15 16:05:05", "BCO/USD|M5", 1, 1500)
	tick("2026-12-16 15:00:05", "BCO/USD|M5", 1, 1500)
	tick("2026-12-16 16:00:05", spy+"|M5", 2, 1500+60+18) // the rest of the first session and the start of the second one
}

// An older store can hold bars of a fund, but without a key its owner never watched one.
func TestAStoreWithoutAnAlpacaKeyCausesNoRequestAndNoFault(t *testing.T) {
	d := sourceStore(t, "BCO/USD|M5")
	now := at(t, "2026-12-15 16:00:05")
	if _, err := marketdata.Upsert(t.Context(), d, spy, "M5", []marketdata.Candle{{Time: now.Add(-time.Hour), Open: 1, High: 1, Low: 1, Close: 1, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer service.Close()
	oanda := &barSource{id: marketdata.SourceOanda, now: now, price: func(time.Time) float64 { return 60 }}
	alpaca := marketdata.NewAlpacaSource(marketdata.StoredAlpacaKey(d), toServer(strings.TrimPrefix(service.URL, "http://")), slog.New(slog.DiscardHandler))
	k, cfg := sourceKeeper(d, func() time.Time { return now }, oanda, alpaca)
	if err := k.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h := cfg.FeedHealth.Load(); calls.Load() != 0 || oanda.calls != 1 || len(h.Failing)+len(h.Stale)+len(h.Changed) != 0 {
		t.Errorf("%d requests to Alpaca, %d to oanda, health %+v", calls.Load(), oanda.calls, h)
	}
}

// The keeper, the flip step and the replay of an open position run over the first session after a price change. Every
// second round has a new keeper on the same store, as after a restart.
func TestOnlyARealJumpReachesTheStopOfAPosition(t *testing.T) {
	const basis = "The prices of ALP/SPY M5 have changed their basis, for example after a split. Remove the instrument in Settings and add it again."
	open := at(t, "2026-12-16 14:30:00")
	oneBar := []time.Time{at(t, "2026-12-15 20:45:00"), at(t, "2026-12-15 20:50:00")}
	for _, c := range []struct {
		name    string
		factor  float64
		none    []time.Time
		applied string // when the source also changes its older bars; empty for a real jump
		trade   string
	}{
		{"a split with three common bars", 0.5, nil, "2026-12-16 09:00:00", ""},
		{"a split with one common bar", 0.5, oneBar, "2026-12-16 09:00:00", ""},
		{"a split with only new bars changed", 0.5, nil, "2026-12-16 18:00:00", ""},
		{"a reverse split with three common bars", 8, nil, "2026-12-16 09:00:00", ""},
		{"a reverse split with one common bar", 8, oneBar, "2026-12-16 09:00:00", ""},
		{"a reverse split with only new bars changed", 8, nil, "2026-12-16 18:00:00", ""},
		{"a real jump", 0.6, nil, "", "stop 60.0 2026-12-16T14:30:00.000000Z"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, d, log := t.Context(), sourceStore(t, spy+"|M5"), slog.New(slog.DiscardHandler)
			fund := &barSource{id: marketdata.SourceAlpaca, now: at(t, "2026-12-15 21:00:05")}
			fund.price = func(bar time.Time) float64 {
				switch {
				case slices.ContainsFunc(c.none, bar.Equal):
					return 0
				case !bar.Before(open) || c.applied != "" && !fund.now.Before(at(t, c.applied)):
					return 100 * c.factor
				}
				return 100
			}
			clock := func() time.Time { return fund.now }
			k, cfg := sourceKeeper(d, clock, fund)
			if err := k.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			side, stop, gran := "long", 90.0, "M5"
			if c.factor > 1 {
				side, stop = "short", 110
			}
			id, err := ledger.Open(ctx, d, "open", ledger.OpenInput{Instrument: spy, Side: side, Notional: 100, Price: 100, Leverage: 1, Stop: stop, Granularity: &gran}, fund.now)
			if err != nil {
				t.Fatal(err)
			}
			// this step handles only the pairs of oanda, so WindowFlips below judges the bars of the fund
			judged := 0
			flips := alert.FlipHook(d, log, &alert.Notify{Location: time.UTC, Judge: func(context.Context, string, string, []marketdata.Candle) (alert.FlipDecision, error) {
				judged++
				return alert.FlipDecision{}, nil
			}})
			closedAt := ""
			for fund.now = open.Add(5*time.Minute + 5*time.Second); closedAt == "" && fund.now.Before(at(t, "2026-12-16 21:21:00")); fund.now = fund.now.Add(5 * time.Minute) {
				if fund.now.Minute()%10 == 0 {
					k, cfg = sourceKeeper(d, clock, fund)
				}
				if err := k.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				start := fund.now.Truncate(5 * time.Minute)
				if err := flips.Run(ctx, scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5), Start: start, End: start.Add(5 * time.Minute), At: fund.now}); err != nil {
					t.Fatal(err)
				}
				bars, err := marketdata.Recent(ctx, d, spy, "M5", marketdata.SignalWindow)
				if err != nil || len(bars) != marketdata.SignalWindow {
					t.Fatalf("%d bars, %v", len(bars), err)
				}
				closed, err := ledger.Replay(ctx, d, "replay "+start.String(), id, bars[len(bars)-1].Time)
				if err != nil {
					t.Fatal(err)
				}
				if closed {
					closedAt = fund.now.Format(time.TimeOnly)
				} else if _, fresh, err := alert.WindowFlips(bars, 1); err != nil || fresh {
					t.Fatalf("a flip at %s, %v", fund.now, err)
				}
			}
			var trade string
			if err := d.QueryRowContext(ctx, `SELECT coalesce((SELECT close_reason || ' ' || close_price || ' ' || close_time FROM ledger_trades), '')`).Scan(&trade); err != nil || trade != c.trade {
				t.Errorf("trade %q, %v, want %q", trade, err, c.trade)
			}
			if want := map[bool]string{true: "21:00:05"}[c.trade != ""]; closedAt != want {
				t.Errorf("closed at %q, want %q", closedAt, want)
			}
			if n := countRows(t, d, `SELECT count(*) FROM candles WHERE close <> 100`); (n > 0) != (c.trade != "") {
				t.Errorf("%d bars with a new price", n)
			}
			if n := countRows(t, d, `SELECT count(*) FROM signals`); n != 0 || judged != 0 {
				t.Errorf("%d signals, %d calls of the filter", n, judged)
			}
			w := httptest.NewRecorder()
			api.New(cfg, queue.NewDB(d), log).Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/health", nil))
			if w.Code != http.StatusOK || strings.Contains(w.Body.String(), basis) != (c.trade == "") {
				t.Errorf("health: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestCycleHooksRunTheWatchAfterTheFlipsAndBeforeTheBot(t *testing.T) {
	var names []string
	for _, h := range cycleHooks(queue.NewDB(nil), runtime.NewGateway(nil, nil), &runtime.LLM{}, "", time.UTC, slog.Default(), new(sync.Map)) {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"rules", "flips", "watch", "bot", "alpaca_flips", "alpaca_bot"}) {
		t.Fatalf("cycle hooks %q", names)
	}
	// the api runs in platform/ and this test in platform/cmd/api
	if _, err := queue.ResolvePaperTerms(nil, strategy.BotFor{}, "WTICO/USD", 70, filepath.Join("../..", spreadsFile)); err != nil {
		t.Fatal(err)
	}
}

var flipStart = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

// flipRig holds the wired hooks on a store whose newest A/USD M5 bar, bar 499, is a fresh buy flip. Every model
// request reaches one fake provider server, which counts it by the host it was sent to.
type flipRig struct {
	d      *sql.DB
	hooks  []scheduler.Hook
	bot    *runtime.LLM // the model of the bot hook
	reply  string
	status int // the HTTP status of the provider
	mu     sync.Mutex
	hosts  []string
	log    bytes.Buffer // the log of the hooks
}

func newFlipRig(t *testing.T, values map[string]any) *flipRig {
	t.Helper()
	r := &flipRig{d: testutil.DB(t), reply: `{"alert": true, "reason": "volume"}`, status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.hosts = append(r.hosts, req.Host)
		w.WriteHeader(r.status)
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": r.reply}}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
	}))
	t.Cleanup(srv.Close)
	r.set(t, settings.FromAPI, map[string]any{"watchers": "A/USD|M5", "PUSHOVER_ENABLED": true, "OPENAI_API_KEY": "k"})
	r.set(t, settings.FromAPI, values)
	price := 1000.0
	var cs []marketdata.Candle
	for i := range 501 { // falls 0.25 a bar, jumps 5 on bar 499 and holds on bar 500
		open := price
		switch {
		case i < 499:
			price -= 0.25
		case i == 499:
			price += 5
		}
		cs = append(cs, marketdata.Candle{Time: flipStart.Add(time.Duration(i) * 5 * time.Minute), Open: open, High: max(open, price) + 0.125,
			Low: min(open, price) - 0.125, Close: price, Volume: 1, Complete: true})
	}
	if _, err := marketdata.Upsert(t.Context(), r.d, "A/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(&r.log, nil))
	gw := runtime.NewGateway(storeSource(r.d), log)
	gw.Record = api.RecordSpend(r.d)
	gw.HTTP = &http.Client{Transport: toServer(strings.TrimPrefix(srv.URL, "http://"))}
	r.bot = &runtime.LLM{GW: gw}
	r.hooks = cycleHooks(queue.NewDB(r.d), gw, r.bot, "", time.UTC, log, new(sync.Map))
	return r
}

// answer sets the HTTP status of the provider and returns the number of requests so far.
func (r *flipRig) answer(status int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
	return len(r.hosts)
}

// toServer sends every request to the test server at this address and keeps the original host in the Host header.
type toServer string

func (s toServer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Host, req.URL.Scheme, req.URL.Host = req.URL.Host, "http", string(s)
	return http.DefaultTransport.RoundTrip(req)
}

func (r *flipRig) set(t *testing.T, o settings.Origin, patch map[string]any) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), r.d, o, patch, nil); err != nil {
		t.Fatal(err)
	}
}

// cycle runs every hook for the M5 cycle that starts when bar i closes, and returns their joined errors.
func (r *flipRig) cycle(t *testing.T, i int) error {
	t.Helper()
	start := flipStart.Add(time.Duration(i+1) * 5 * time.Minute)
	var errs []error
	for _, h := range r.hooks {
		errs = append(errs, h.Run(t.Context(), scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5),
			Start: start, End: start.Add(5 * time.Minute), At: start}))
	}
	return errors.Join(errs...)
}

// state is the model requests, the row counts and the flip row.
func (r *flipRig) state(t *testing.T) string {
	t.Helper()
	var s string
	if err := r.d.QueryRow(`SELECT 'signals=' || (SELECT count(*) FROM signals) || ' snapshots=' || (SELECT count(*) FROM signal_snapshots) ||
		' pending=' || (SELECT count(*) FROM alert_deliveries WHERE adapter = 'pushover' AND status = 'pending') ||
		' deliveries=' || (SELECT count(*) FROM alert_deliveries) || ' spend=' || (SELECT count(*) FROM model_spend WHERE call_site = 'alert_filter') ||
		'/' || (SELECT count(*) FROM model_spend) ||
		coalesce((SELECT ' ' || verdict || ' ' || coalesce(reason, '-') || ' ' || notified FROM signals WHERE kind = 'supertrend-flip'), '')`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("requests=%d %s", len(r.hosts), s)
}

// A new store has no model key and no botModelCalls. The flip, which is also a bot event, reaches no model and no phone,
// also when Pushover is on without its keys.
func TestCycleHooksOfANewStoreSendNothingAndMakeNoPaidCall(t *testing.T) {
	t.Chdir("../..") // the api runs in platform/, where the bot finds its spreads file
	for _, tc := range []struct {
		pushover       any
		want, delivery string
	}{
		{nil, "requests=0 signals=1 snapshots=1 pending=0 deliveries=0 spend=0/0 unfiltered - 1", ""},
		{true, "requests=0 signals=1 snapshots=1 pending=1 deliveries=1 spend=0/0 unfiltered - 1",
			"1 pushover: PUSHOVER_TOKEN or PUSHOVER_USER is not set"},
	} {
		r := newFlipRig(t, map[string]any{"OPENAI_API_KEY": nil, "PUSHOVER_ENABLED": tc.pushover,
			"bot": map[string]any{"bots": map[string]any{"A/USD|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}})
		if err := ledger.Seed(t.Context(), r.d, firstBalance, flipStart); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Exec(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
			VALUES ('trend',1,'rules','test',?,true,false,false)`, db.TS(flipStart)); err != nil {
			t.Fatal(err)
		}
		if err := r.cycle(t, 499); err != nil || r.state(t) != tc.want {
			t.Fatalf("pushover %v: got %s %v\nwant %s", tc.pushover, r.state(t), err, tc.want)
		}
		// The bot settled the bar and stopped before the snapshot of a decision.
		var marks, decisions int
		if err := r.d.QueryRow(`SELECT (SELECT count(*) FROM ledger_requests WHERE op = 'mark'), (SELECT count(*) FROM snapshots)`).
			Scan(&marks, &decisions); err != nil || marks != 1 || decisions != 0 {
			t.Fatalf("pushover %v: %d marks, %d decisions %v", tc.pushover, marks, decisions, err)
		}
		if !strings.Contains(r.log.String(), `reason="paid model calls are off"`) {
			t.Fatalf("pushover %v: the bot stopped for another reason: %s", tc.pushover, r.log.String())
		}
		var sent atomic.Int32
		phone := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent.Add(1) }))
		defer phone.Close()
		push, at := alert.NewPushover(r.d), flipStart.Add(500*5*time.Minute)
		push.URL = phone.URL
		// a queued row is due at the wall clock, which is past the bars of the rig
		if _, err := r.d.Exec(`UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(at)); err != nil {
			t.Fatal(err)
		}
		d := alert.Dispatcher{DB: r.d, Adapters: []alert.Adapter{push}, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return at }}
		if err := d.Tick(t.Context()); err != nil || sent.Load() != 0 {
			t.Fatalf("pushover %v: %d messages sent %v", tc.pushover, sent.Load(), err)
		}
		var delivery string // the attempts and the last error of the queued message
		if err := r.d.QueryRow(`SELECT coalesce((SELECT attempts || ' ' || coalesce(last_error, '-') FROM alert_deliveries), '')`).
			Scan(&delivery); err != nil || delivery != tc.delivery {
			t.Fatalf("pushover %v: delivery %q %v, want %q", tc.pushover, delivery, err, tc.delivery)
		}
	}
}

// The flags that an older store can still hold change nothing.
func TestCycleHooksJudgeAFlipWhateverTheOldOwnerFlags(t *testing.T) {
	for _, tc := range []struct{ owner, reply, want string }{
		{"", `{"alert": true, "reason": "volume"}`, "requests=1 signals=1 snapshots=1 pending=1 deliveries=1 spend=1/1 alert volume 1"},
		{"node", `{"alert": true, "reason": "volume"}`, "requests=1 signals=1 snapshots=1 pending=1 deliveries=1 spend=1/1 alert volume 1"},
		{"go", `{"alert": false, "reason": "chop"}`, "requests=1 signals=1 snapshots=1 pending=0 deliveries=0 spend=1/1 suppress chop 0"},
	} {
		r := newFlipRig(t, map[string]any{"provider": "openai"})
		r.reply = tc.reply
		if tc.owner != "" {
			testutil.StoreOldOwnerFlags(t, r.d, tc.owner)
		}
		for run := range 2 { // the second run repeats the cycle
			if err := r.cycle(t, 499); err != nil || r.state(t) != tc.want {
				t.Fatalf("owner %q, run %d: got %s %v\nwant %s", tc.owner, run, r.state(t), err, tc.want)
			}
		}
		if r.hosts[0] != "api.openai.com" {
			t.Fatalf("request to %v", r.hosts)
		}
	}
}

func TestCycleHooksSendFlipsUnfilteredWithoutAProvider(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "none"})
	if err := r.cycle(t, 499); err != nil || r.state(t) != "requests=0 signals=1 snapshots=1 pending=1 deliveries=1 spend=0/0 unfiltered - 1" {
		t.Fatalf("%s %v", r.state(t), err)
	}
}

func TestCycleHooksKeepTheAlertAtTheDailyCap(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "openai-compatible", "OPENAI_BASE_URL": "https://compat.example", "model": "m",
		"llmFallbackProvider": "openai", "llmDailyCapUsd": 1.0})
	if _, err := r.d.Exec(`INSERT INTO model_spend (call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
		VALUES ('chat', 'p', 'm', 'm', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	const want = "requests=0 signals=1 snapshots=1 pending=1 deliveries=1 spend=0/1 alert filter error: "
	if err := r.cycle(t, 499); err != nil || !strings.HasPrefix(r.state(t), want) {
		t.Fatalf("%s %v", r.state(t), err)
	}
	// below the cap the same settings reach the primary endpoint
	if _, err := r.d.Exec(`DELETE FROM model_spend; DELETE FROM signals`); err != nil {
		t.Fatal(err)
	}
	if err := r.cycle(t, 499); err != nil || !slices.Equal(r.hosts, []string{"compat.example"}) {
		t.Fatalf("%v %v", r.hosts, err)
	}
}

// The bot and the filter use the same address here. The refused sixth call shows that the breaker of the failing side is open.
func TestCycleHooksKeepTheBreakersOfTheBotAndTheFilterApart(t *testing.T) {
	const overloaded = 529
	ask := func(r *flipRig) error {
		_, err := r.bot.Complete(t.Context(), []map[string]any{{"role": "user", "content": "x"}})
		return err
	}
	judge := func(r *flipRig) {
		t.Helper()
		if _, err := r.d.Exec(`DELETE FROM signals`); err != nil {
			t.Fatal(err)
		}
		if err := r.cycle(t, 499); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the bot fails", func(t *testing.T) {
		r := newFlipRig(t, map[string]any{"provider": "openai"})
		r.answer(overloaded)
		for range 6 {
			if err := ask(r); err == nil {
				t.Fatal("a failed bot call returned no error")
			}
		}
		if n := r.answer(http.StatusOK); n != 5 {
			t.Fatalf("%d requests of the bot, want 5", n)
		}
		judge(r)
		if want := "requests=6 signals=1 snapshots=1 pending=1 deliveries=1 spend=1/1 alert volume 1"; r.state(t) != want {
			t.Fatalf("got %s, want %s", r.state(t), want)
		}
	})
	t.Run("the filter fails", func(t *testing.T) {
		r := newFlipRig(t, map[string]any{"provider": "openai"})
		r.answer(overloaded)
		for range 6 {
			judge(r)
		}
		if n := r.answer(http.StatusOK); n != 5 {
			t.Fatalf("%d requests of the filter, want 5", n)
		}
		if err := ask(r); err != nil || r.answer(http.StatusOK) != 6 {
			t.Fatalf("the bot call after the failures of the filter: %v, requests to %v", err, r.hosts)
		}
	})
}

func TestCycleHooksJudgeAFlipAfterAFailedPromptRead(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "openai"})
	if _, err := r.d.Exec(`ALTER TABLE prompt_versions RENAME TO hidden`); err != nil {
		t.Fatal(err)
	}
	if err := r.cycle(t, 499); err == nil || !strings.Contains(err.Error(), "prompt_versions") ||
		r.state(t) != "requests=0 signals=0 snapshots=0 pending=0 deliveries=0 spend=0/0" {
		t.Fatalf("%s %v", r.state(t), err)
	}
	if _, err := r.d.Exec(`ALTER TABLE hidden RENAME TO prompt_versions`); err != nil {
		t.Fatal(err)
	}
	if err := r.cycle(t, 500); err != nil || r.state(t) != "requests=1 signals=1 snapshots=1 pending=1 deliveries=1 spend=1/1 alert volume 1" {
		t.Fatalf("%s %v", r.state(t), err)
	}
}

// rule stores an active M5 rule dated before the bars of the rig.
func (r *flipRig) rule(t *testing.T, instrument string, cond domain.Condition) {
	t.Helper()
	s := rules.Store{DB: r.d, Now: func() time.Time { return flipStart }}
	if _, err := s.Create(t.Context(), domain.Rule{Version: 1, Instrument: instrument, Timeframe: "M5", Mode: "once",
		ExpiresAt: flipStart.Add(7 * 24 * time.Hour), Conditions: []domain.Condition{cond}}); err != nil {
		t.Fatal(err)
	}
}

// fires lists the stored fires as instrument and bar number.
func (r *flipRig) fires(t *testing.T) string {
	t.Helper()
	var s string
	if err := r.d.QueryRow(`SELECT coalesce(group_concat(instrument || ' ' || CAST(round((julianday(bar_time) - julianday(?)) * 288) AS INTEGER), ', '), '')
		FROM alert_rule_fires JOIN alert_rules ON id = rule_id`, flipStart.Format(time.RFC3339)).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCycleHooksFireARuleAndQueueItsMessage(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "openai"})
	r.rule(t, "A/USD", domain.Condition{Kind: "close_beyond", Dir: "below", Level: 875.5})
	if err := r.cycle(t, 498); err != nil || r.fires(t) != "A/USD 498" { // the lowest close, without a flip or an impulse
		t.Fatalf("fires %q %v", r.fires(t), err)
	}
	if got := r.state(t); got != "requests=0 signals=0 snapshots=0 pending=1 deliveries=1 spend=0/0" {
		t.Fatal(got)
	}
	var journal int
	if err := r.d.QueryRow(`SELECT count(*) FROM ledger_journal`).Scan(&journal); err != nil || journal != 0 {
		t.Fatalf("%d journal rows %v", journal, err)
	}
}

func TestCycleHooksFireARuleOnAFlipThatTheFilterSuppresses(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "openai"})
	r.reply = `{"alert": false, "reason": "chop"}`
	r.rule(t, "A/USD", domain.Condition{Kind: "fresh_flip", Filter: "buy"})
	if err := r.cycle(t, 499); err != nil || r.fires(t) != "A/USD 499" ||
		r.state(t) != "requests=1 signals=1 snapshots=1 pending=1 deliveries=1 spend=1/1 suppress chop 0" {
		t.Fatalf("fires %q, %s %v", r.fires(t), r.state(t), err)
	}
	var id string
	if err := r.d.QueryRow(`SELECT alert_id FROM alert_deliveries`).Scan(&id); err != nil || !strings.HasSuffix(id, "|rule-1") {
		t.Fatalf("queued %q %v", id, err)
	}
}

func TestCycleHooksRunTheFlipsAfterAFailedRuleInstrument(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "none", "watchers": "A/USD|M5,B/USD|M5"})
	if _, err := r.d.Exec(`INSERT INTO candles SELECT 'B/USD', granularity, time, open, high, low, close, volume FROM candles;
		CREATE TRIGGER boom BEFORE UPDATE ON alert_rules WHEN NEW.instrument = 'A/USD' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	for _, inst := range []string{"A/USD", "B/USD"} {
		r.rule(t, inst, domain.Condition{Kind: "fresh_flip"})
	}
	runner := scheduler.Runner{DB: r.d, Hooks: r.hooks, Log: slog.New(slog.DiscardHandler)}
	if err := runner.Tick(t.Context(), flipStart.Add(500*5*time.Minute+110*time.Second)); err != nil {
		t.Fatal(err)
	}
	runner.Wait()
	var outcome, detail string
	var flips int
	if err := r.d.QueryRow(`SELECT outcome, detail, (SELECT count(*) FROM signals WHERE kind = 'supertrend-flip') FROM cycle_cursor`).
		Scan(&outcome, &detail, &flips); err != nil {
		t.Fatal(err)
	}
	if r.fires(t) != "B/USD 499" || outcome != "hook_error" || detail != "rules" || flips != 2 {
		t.Fatalf("fires %q, outcome %s %s, %d flips", r.fires(t), outcome, detail, flips)
	}
}

func TestMachineZone(t *testing.T) {
	dir := t.TempDir()
	link := func(name, target string) string {
		p := filepath.Join(dir, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	berlin, odd := link("berlin", "/var/db/timezone/zoneinfo/Europe/Berlin"), link("odd", "/etc/zone")
	for _, tc := range []struct {
		tz, link, want string
		warn           bool
	}{
		{"America/New_York", berlin, "America/New_York", false},
		{":America/New_York", berlin, "America/New_York", false},
		{"", berlin, "Europe/Berlin", false},
		{":", berlin, "Europe/Berlin", false},
		{"Local", berlin, "Europe/Berlin", false},
		{"No/Zone", berlin, "Europe/Berlin", true},
		{"No/Zone", odd, "UTC", true},
		{"", odd, "UTC", true},
		{"", filepath.Join(dir, "missing"), "UTC", true},
	} {
		var log strings.Builder
		if z := machineZone(tc.tz, tc.link, slog.New(slog.NewTextHandler(&log, nil))); z.String() != tc.want ||
			strings.Contains(log.String(), "level=WARN") != tc.warn || strings.Contains(log.String(), "zone="+tc.want) != tc.warn {
			t.Errorf("TZ %q, link %s: %s, log %q", tc.tz, tc.link, z, log.String())
		}
	}
}

func TestParseOriginsAcceptsHostPortAndOriginForms(t *testing.T) {
	got := parseOrigins(" localhost:3000, http://console.lan:3000 ,https://ops.example/, box:3000/path,,")
	want := []string{"localhost:3000", "console.lan:3000", "ops.example", "box:3000"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseOrigins = %q, want %q", got, want)
	}
}

// recorder collects run's events and the loops' own steps in one ordered list.
type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(e string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

// Write makes the recorder a log that a test can read while the program runs.
func (r *recorder) Write(line []byte) (int, error) {
	r.add(string(line))
	return len(line), nil
}

// testPlane counts loop passes and records loop exits and the pool close.
func testPlane(addr string, rec *recorder, passes *atomic.Int32, served chan<- struct{}) plane {
	loop := func(name string) func(context.Context) {
		return func(ctx context.Context) {
			passes.Add(1)
			<-ctx.Done()
			rec.add(name + " returned")
		}
	}
	return plane{
		addr:    addr,
		log:     slog.New(slog.DiscardHandler),
		handler: http.NotFoundHandler(),
		reaper:  loop("reaper"),
		deliver: loop("deliver"),
		candles: loop("candles"),
		news:    loop("news"),
		cycles:  loop("cycles"),
		monitor: loop("monitor"),
		reviews: loop("reviews"),
		alpaca:  loop("alpaca"),
		prices:  loop("prices"),
		close:   func() { rec.add("pool closed") },
		event: func(e string) {
			rec.add(e)
			if e == "serve" && served != nil {
				close(served)
			}
		},
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestRunOnAnOccupiedPortFailsBeforeAnyLoop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var rec recorder
	var passes atomic.Int32
	if err := run(context.Background(), testPlane(ln.Addr().String(), &rec, &passes, nil)); err == nil {
		t.Fatal("run on an occupied port must return an error")
	}
	if n := passes.Load(); n != 0 {
		t.Fatalf("reaper and monitor ran %d passes after a failed bind", n)
	}
	if ev := rec.list(); len(ev) != 0 {
		t.Fatalf("events after a failed bind: %q", ev)
	}
}

func TestRunBindsThenStartsLoopsThenServes(t *testing.T) {
	var rec recorder
	var passes atomic.Int32
	served := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	addr := freeAddr(t)
	done := make(chan error, 1)
	go func() { done <- run(ctx, testPlane(addr, &rec, &passes, served)) }()
	awaitServe(t, served, done)
	if got, want := rec.list()[:11], []string{"listen", "reaper", "deliver", "candles", "news", "cycles", "monitor", "reviews", "alpaca", "prices", "serve"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("startup order %q, want %q", got, want)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// offline refuses every outbound request.
type offline struct{}

func (offline) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the test has no network")
}

// The api starts the position monitor: health reports a clean monitor pass. It also starts the weekly strategy review,
// which stores its first review at once.
func TestStartRunsTheMonitorAndTheReview(t *testing.T) {
	for _, k := range []string{"MS_PULLBACK_JOURNAL", "MS_PULLBACK_START"} {
		t.Setenv(k, "")
	}
	local := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	network := http.DefaultTransport
	http.DefaultTransport = offline{} // the keeper and the other loops use it
	defer func() { http.DefaultTransport = network }()

	path := filepath.Join(t.TempDir(), "ms.db")
	d, release, err := db.OpenStack(t.Context(), path, "test")
	if err != nil {
		t.Fatal(err)
	}
	testutil.StoreOldOwnerFlags(t, d, "node") // an older store can hold them, and the start ignores them
	release()                                 // start takes the lock
	if d, err = db.Open(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ctx, cancel := context.WithCancel(t.Context())
	addr, done := freeAddr(t), make(chan error, 1)
	go func() {
		done <- start(ctx, slog.New(slog.DiscardHandler), addr, path, false, "w", "i")
	}()
	var pass any
	var reviews int
	for deadline := time.Now().Add(10 * time.Second); (pass == nil || reviews == 0) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := d.QueryRow(`SELECT count(*) FROM strategy_reviews`).Scan(&reviews); err != nil {
			t.Error(err)
			break
		}
		resp, err := local.Get("http://" + addr + "/api/v1/health")
		if err != nil {
			continue // not listening yet
		}
		var h struct {
			Monitor map[string]any `json:"monitor"`
		}
		err = json.NewDecoder(resp.Body).Decode(&h)
		resp.Body.Close()
		if err != nil {
			t.Error(err)
			break
		}
		pass = h.Monitor["lastPassAgeSeconds"]
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pass == nil {
		t.Fatal("health reports no monitor pass")
	}
	if reviews != 1 {
		t.Fatalf("%d strategy reviews after the start, want 1", reviews)
	}
}

// An MS_SETTINGS that is left in the environment names a file with other values. The api must not import it at a start
// and must not ask it for the prediction consent, neither to grant it nor to block it.
func TestStartIgnoresALegacySettingsFile(t *testing.T) {
	for _, k := range []string{"MS_PULLBACK_JOURNAL", "MS_PULLBACK_START"} {
		t.Setenv(k, "")
	}
	for _, name := range []string{"settings-import", "strategies-import", "memories-import"} {
		if _, err := os.Stat(filepath.Join("..", name)); !os.IsNotExist(err) {
			t.Errorf("the command %s still exists: %v", name, err)
		}
	}
	local := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	network := http.DefaultTransport
	http.DefaultTransport = offline{}
	defer func() { http.DefaultTransport = network }()

	dir := t.TempDir()
	path, file := filepath.Join(dir, "ms.db"), filepath.Join(dir, "settings.json")
	t.Setenv("MS_SETTINGS", file)
	_, release, err := db.OpenStack(t.Context(), path, "test") // creates the tables
	if err != nil {
		t.Fatal(err)
	}
	release() // start takes the lock
	d, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO strategies (engine_id,name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES (1,'trend',1,'go edit','console','2026-07-01T00:00:00.000000Z',1,0,0);
		INSERT INTO standing_rules (source_key,content,weight,source,archived,created_at,updated_at)
		VALUES ('memory:1','go edit',2,'chat',0,'2026-07-01T00:00:00.000000Z','2026-07-02T00:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	stored := func() (out string) {
		t.Helper()
		if err := d.QueryRow(`SELECT (SELECT json_group_array(json_array(key,value,revision)) FROM settings) ||
			(SELECT json_group_array(json_array(engine_id,name,version,prompt,active,archived)) FROM strategies) ||
			(SELECT json_group_array(json_array(source_key,content,weight,archived,updated_at)) FROM standing_rules) ||
			(SELECT max(revision) FROM settings_revisions)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, tc := range []struct {
		name, enabled, file string
		predict             int // no candle is stored, so an allowed request answers 404
	}{
		{"legacy consent off", "1", `{"predictionEnabled":"0","TYPESAFE_API_KEY":"legacy","watchers":"XAU/USD|H1","port":1}`, http.StatusNotFound},
		{"legacy consent on", "0", `{"predictionEnabled":"1","TYPESAFE_API_KEY":"go-key","watchers":"XAU/USD|H1"}`, http.StatusConflict},
		{"broken file", "1", `{`, http.StatusNotFound},
	} {
		if err := os.WriteFile(file, []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{
			"predictionEnabled": tc.enabled, "TYPESAFE_API_KEY": "go-key", "watchers": "WTICO/USD|M5"}, nil); err != nil {
			t.Fatal(err)
		}
		before := stored()
		ctx, cancel := context.WithCancel(t.Context())
		addr, done := freeAddr(t), make(chan error, 1)
		go func() {
			done <- start(ctx, slog.New(slog.DiscardHandler), addr, path, false, "w", "i")
		}()
		var resp *http.Response
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if resp, err = local.Post("http://"+addr+"/api/v1/predict", "application/json", strings.NewReader(`{"instrument":"WTICO/USD","granularity":"M5"}`)); err == nil {
				break
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(tc.name, err)
		}
		if err != nil {
			t.Fatal(tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.predict {
			t.Errorf("%s: the prediction answers %d, want %d", tc.name, resp.StatusCode, tc.predict)
		}
		if after := stored(); after != before {
			t.Errorf("%s: the start changed the Go stores: %s, was %s", tc.name, after, before)
		}
	}
}

func TestAnOpenListenAddressNeedsALogin(t *testing.T) {
	const login = "ops:fake-password-for-tests"
	for addr, loopback := range map[string]bool{"0.0.0.0:8080": false, ":8080": false, "127.0.0.1:8080": true, "[::1]:8080": true, "localhost:8080": true,
		"[::]:8080": false, "192.0.2.1:8080": false, "api.test:8080": false, "127.0.0.1": false} {
		_, err := consoleLogin("", addr)
		if (err == nil) != loopback {
			t.Errorf("%s without a login: %v", addr, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "set MS_LOGIN") || !strings.Contains(err.Error(), "listen on loopback")) {
			t.Errorf("%s: the message names no recovery: %v", addr, err)
		}
		if got, err := consoleLogin(login, addr); err != nil || got == (api.Login{}) {
			t.Errorf("%s with a login: refused %v, or no login is read", addr, err != nil)
		}
	}
}

func TestStartRefusesABadLoginOrAnOpenAddressBeforeItOpensTheDatabase(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a start that is not refused ends at once
	for i, tc := range []struct{ login, addr, want string }{
		{"ops:too-short", "127.0.0.1:0", "correct it"},
		{"no-separator-in-this-value", "127.0.0.1:0", "correct it"},
		{"", "0.0.0.0:0", "listen on loopback"},
	} {
		t.Setenv("MS_LOGIN", tc.login)
		path := filepath.Join(t.TempDir(), "ms.db")
		err := start(ctx, slog.New(slog.DiscardHandler), tc.addr, path, false, "w", "i")
		if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("case %d on %s: started %v, or the message lacks %q", i, tc.addr, err == nil, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), "too-short") || strings.Contains(err.Error(), "no-separator")) {
			t.Error("the message holds the value of MS_LOGIN")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: the refused start touched the database: %v", tc.addr, err)
		}
	}
}

func TestStartAsksForTheLoginOfMSLOGIN(t *testing.T) {
	for _, k := range []string{"MS_PULLBACK_JOURNAL", "MS_PULLBACK_START"} {
		t.Setenv(k, "")
	}
	t.Setenv("MS_LOGIN", "ops:fake-password-for-tests")
	local := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	network := http.DefaultTransport
	http.DefaultTransport = offline{}
	defer func() { http.DefaultTransport = network }()
	ctx, cancel := context.WithCancel(t.Context())
	addr, done := freeAddr(t), make(chan error, 1)
	path := filepath.Join(t.TempDir(), "ms.db")
	var log bytes.Buffer
	command := func(name string, want int) string {
		var out, errOut bytes.Buffer
		if got := recoveryCode(t.Context(), path, name, &out, &errOut); got != want || (want == 0) != (out.Len() == 17) || (want == 0) != (errOut.Len() == 0) {
			t.Errorf("the command for %q ends with %d, %d characters and the message %q", name, got, out.Len(), &errOut)
		}
		return out.String()
	}
	command("ops", 1) // no database
	go func() {
		done <- start(ctx, slog.New(slog.NewTextHandler(&log, nil)), addr, path, false, "w", "i")
	}()
	code := 0
	for deadline := time.Now().Add(10 * time.Second); code == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if resp, err := local.Get("http://" + addr + "/api/v1/settings"); err == nil {
			resp.Body.Close()
			code = resp.StatusCode
		}
	}
	first := command("ops", 0) // beside the api
	command("other", 1)
	cancel()
	if err := <-done; err != nil {
		t.Fatal("the start with a login ends with an error")
	}
	if code != http.StatusUnauthorized {
		t.Fatalf("settings answer %d without a session, want 401", code)
	}
	if !strings.Contains(log.String(), "entry.sh recovery-code ops") {
		t.Error("the log of the start does not name the command")
	}
	if !regexp.MustCompile(`^[A-Z2-7]{16}\n$`).MatchString(first) || command("ops", 0) == first {
		t.Error("a recovery code has another form, or the command repeats it")
	}
	t.Setenv("MS_LOGIN", "")
	var out, errOut bytes.Buffer
	if got := recoveryCode(t.Context(), path, "ops", &out, &errOut); got != 0 || out.Len() != 17 || !strings.Contains(errOut.String(), `"ops"`) {
		t.Errorf("without MS_LOGIN the command ends with %d and the message %q", got, &errOut)
	}
}

// content returns the instruments, the paper account and the ledger journal of d.
func content(t *testing.T, d *sql.DB) (instruments, account, journal string) {
	t.Helper()
	if err := d.QueryRow(`SELECT (SELECT json_group_array(json_array(symbol,name,market) ORDER BY symbol) FROM instruments),
		(SELECT json_group_array(json_array(id,starting_balance,cash,halted,created_at,peak_equity)) FROM ledger_account),
		(SELECT json_group_array(json_array(id,at,action,context)) FROM ledger_journal)`).Scan(&instruments, &account, &journal); err != nil {
		t.Fatal(err)
	}
	return instruments, account, journal
}

// symbolList writes an instrument list with the given text and returns its path.
func symbolList(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "symbols.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	goldList   = `{"markets": {"commodities": [{"symbol": "XAU/USD", "name": "Gold"}]}}`
	longerList = `{"markets": {"commodities": [{"symbol": "XAU/USD", "name": "Gold"}], "crypto": [{"symbol": "BTC/USD", "name": "Bitcoin"}]}}`
	goldRow    = `[["XAU/USD","Gold","commodities"]]`
)

// The api starts in platform/ with the list of the repository, and in a directory without the list.
func TestStartFillsAnEmptyDatabaseAndStartsWithoutAList(t *testing.T) {
	fakeNode(t, "exit 1") // in platform/, the api runs the script of FXEmpire after its start
	for _, k := range []string{"MS_PULLBACK_JOURNAL", "MS_PULLBACK_START", "MS_LOGIN"} {
		t.Setenv(k, "")
	}
	local := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	network := http.DefaultTransport
	http.DefaultTransport = offline{}
	defer func() { http.DefaultTransport = network }()
	platform, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(platform, candleSymbols))
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Markets map[string][]map[string]string `json:"markets"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for market, instruments := range list.Markets {
		for _, i := range instruments {
			rows = append(rows, []string{i["symbol"], i["name"], market})
		}
	}
	slices.SortFunc(rows, slices.Compare)
	var want strings.Builder
	enc := json.NewEncoder(&want)
	enc.SetEscapeHTML(false) // SQLite writes the & of a name as it is
	if err := enc.Encode(rows); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, dir, instruments string
		log                    []string
		accounts               int
	}{
		{"platform", platform, strings.TrimSpace(want.String()), []string{"level=INFO msg=\"filled an empty database"}, 1},
		{"no list", t.TempDir(), "[]", []string{"level=ERROR msg=\"the first content is not complete", "level=ERROR msg=\"news poll off"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			path := filepath.Join(t.TempDir(), "ms.db")
			var out recorder
			log := func() string { return strings.Join(out.list(), "") }
			lacks := func() []string { // both slow sources are read in each case, and fail
				want := append([]string{`msg="news source failed" source=fxempire`, `msg="news source failed" source=truth-social`}, tc.log...)
				return slices.DeleteFunc(want, func(line string) bool { return strings.Contains(log(), line) })
			}
			ctx, cancel := context.WithCancel(t.Context())
			addr, done := freeAddr(t), make(chan error, 1)
			go func() {
				done <- start(ctx, slog.New(slog.NewTextHandler(&out, nil)), addr, path, false, "worker-secret", "ingest-secret")
			}()
			code := 0
			for deadline := time.Now().Add(10 * time.Second); code == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if resp, err := local.Get("http://" + addr + "/api/v1/health"); err == nil {
					resp.Body.Close()
					code = resp.StatusCode
				}
			}
			var sources []byte
			if resp, err := local.Get("http://" + addr + "/api/v1/sources"); err == nil {
				sources, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			// before the stop, because a stopped read logs nothing
			for deadline := time.Now().Add(10 * time.Second); len(lacks()) > 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			}
			cancel()
			if err := <-done; err != nil || code != http.StatusOK {
				t.Fatalf("health answers %d, the start ends with %v", code, err)
			}
			if !strings.Contains(string(sources), `"id":"alpaca"`) || !strings.Contains(string(sources), `"reason":"no_key"`) || strings.Contains(log(), "alpaca request") {
				t.Errorf("a program without a key: sources %s, log %s", sources, log())
			}
			d, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if got, _, _ := content(t, d); got != tc.instruments {
				t.Errorf("instruments %s, want %s", got, tc.instruments)
			}
			var accounts int
			if err := d.QueryRow(`SELECT count(*) FROM ledger_account WHERE starting_balance = 10000 AND cash = 10000`).Scan(&accounts); err != nil || accounts != tc.accounts {
				t.Errorf("%d accounts with 10,000, want %d: %v", accounts, tc.accounts, err)
			}
			if lines := lacks(); len(lines) > 0 {
				t.Errorf("the log lacks %q: %s", lines, log())
			}
			for _, line := range out.list() {
				if strings.Contains(line, "filled an empty") && (strings.Contains(line, path) || strings.Contains(line, "secret")) {
					t.Errorf("the log line names a path or a secret: %s", line)
				}
			}
		})
	}
}

// The three starts use one file: a new one, the same after a newer program changed it, and the same with an equal version.
func TestStartReportsANewerSchemaUntilTheVersionsAreEqual(t *testing.T) {
	for _, k := range []string{"MS_PULLBACK_JOURNAL", "MS_PULLBACK_START", "MS_LOGIN"} {
		t.Setenv(k, "")
	}
	local := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	network := http.DefaultTransport
	http.DefaultTransport = offline{}
	defer func() { http.DefaultTransport = network }()
	path := filepath.Join(t.TempDir(), "ms.db")
	for i, step := range []int{0, 1, -1} {
		if step != 0 {
			d, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			var version int
			err = d.QueryRow(`PRAGMA user_version`).Scan(&version)
			if err == nil {
				_, err = d.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version+step))
			}
			d.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		var out strings.Builder // read after start has returned
		ctx, cancel := context.WithCancel(t.Context())
		addr, done := freeAddr(t), make(chan error, 1)
		go func() {
			done <- start(ctx, slog.New(slog.NewTextHandler(&out, nil)), addr, path, false, "w", "i")
		}()
		var h struct {
			OK       bool
			Degraded []struct{ Name, Detail string }
		}
		for deadline := time.Now().Add(10 * time.Second); !h.OK && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if resp, err := local.Get("http://" + addr + "/api/v1/health"); err == nil {
				err = json.NewDecoder(resp.Body).Decode(&h)
				resp.Body.Close()
				if err != nil {
					t.Error(err)
					break
				}
			}
		}
		cancel()
		if err := <-done; err != nil || !h.OK {
			t.Fatalf("start %d: health %+v, the start ends with %v", i, h, err)
		}
		want, conditions := 0, 0
		if step == 1 {
			want = 1
		}
		for _, c := range h.Degraded {
			if c.Name == "schema_newer" && strings.HasPrefix(c.Detail, "a newer version of the program changed the database; ") {
				conditions++
			}
		}
		if warnings := strings.Count(out.String(), `level=WARN msg="a newer version of the program changed the database`); conditions != want || warnings != want {
			t.Errorf("start %d: %d conditions and %d warnings, want %d of each: %+v", i, conditions, warnings, want, h.Degraded)
		}
	}
}

func TestFirstContentKeepsADatabaseWithAnInstrument(t *testing.T) {
	const instrument = `INSERT INTO instruments (symbol,name,market) VALUES ('SMOKE/TEST','Smoke test','test');`
	for name, setup := range map[string]string{
		"without an account": instrument,
		"with an account": instrument + `INSERT INTO ledger_account (id,starting_balance,cash,created_at) VALUES (1,500,400,'2026-01-02T12:00:00.000000Z');
			INSERT INTO ledger_journal (at,action,context) VALUES ('2026-01-02T12:00:00.000000Z','init','{}')`,
	} {
		t.Run(name, func(t *testing.T) {
			d := testutil.DB(t)
			if _, err := d.Exec(setup); err != nil {
				t.Fatal(err)
			}
			i, a, j := content(t, d)
			if err := firstContent(t.Context(), d, symbolList(t, longerList), slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			if i2, a2, j2 := content(t, d); i2 != i || a2 != a || j2 != j {
				t.Errorf("the start changed %s %s %s to %s %s %s", i, a, j, i2, a2, j2)
			}
		})
	}
}

func TestFirstContentKeepsAnExistingAccount(t *testing.T) {
	// 500 is the account of a Node book, and 10,000 is the account that a crash before the instruments leaves
	for _, balance := range []float64{500, firstBalance} {
		d := testutil.DB(t)
		if err := ledger.Seed(t.Context(), d, balance, flipStart); err != nil {
			t.Fatal(err)
		}
		_, a, j := content(t, d)
		if err := firstContent(t.Context(), d, symbolList(t, goldList), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		if i, a2, j2 := content(t, d); i != goldRow || a2 != a || j2 != j {
			t.Errorf("balance %v: %s %s %s, want %s %s %s", balance, i, a2, j2, goldRow, a, j)
		}
		var accounts, inits int
		if err := d.QueryRow(`SELECT (SELECT count(*) FROM ledger_account), (SELECT count(*) FROM ledger_journal WHERE action='init')`).Scan(&accounts, &inits); err != nil || accounts != 1 || inits != 1 {
			t.Errorf("balance %v: %d accounts and %d init entries, want one each: %v", balance, accounts, inits, err)
		}
	}
}

// A start of another version keeps the funds, and the version before, which has no source for them, still serves its pages.
func TestTheFundsOfAlpacaSurviveAnotherVersion(t *testing.T) {
	d, log := testutil.DB(t), slog.New(slog.DiscardHandler)
	if err := firstContent(t.Context(), d, symbolList(t, goldList), log); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error { return marketdata.AddAlpacaFunds(t.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
	rows := func() (out string) {
		if err := d.QueryRow(`SELECT json_group_array(json_array(symbol,name,market,source,provider_symbol,kind) ORDER BY symbol) FROM instruments`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := rows()
	if strings.Count(before, `"alpaca"`) != 4 {
		t.Fatalf("stored %s", before)
	}
	if err := db.MigrateSQLite(t.Context(), d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	if err := firstContent(t.Context(), d, symbolList(t, longerList), log); err != nil {
		t.Fatal(err)
	}
	h := api.New(api.Config{Feeds: marketdata.NewFeeds(d, marketdata.Oanda{Client: &http.Client{Transport: offline{}}})}, queue.NewDB(d), log).Handler()
	for path, want := range map[string]int{"health": 200, "desk": 200, "instruments/alp-spy": 200, "instruments/alp-spy/price": 502} {
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/"+path, nil)); w.Code != want {
			t.Errorf("%s: %d %s, want %d", path, w.Code, w.Body, want)
		}
	}
	if after := rows(); after != before {
		t.Errorf("the funds changed from %s to %s", before, after)
	}
}

func TestFirstContentOfASecondStartWritesNothing(t *testing.T) {
	d := testutil.DB(t)
	log := slog.New(slog.DiscardHandler)
	if err := firstContent(t.Context(), d, symbolList(t, goldList), log); err != nil {
		t.Fatal(err)
	}
	i, a, j := content(t, d)
	if i != goldRow {
		t.Fatalf("instruments %s, want %s", i, goldRow)
	}
	if err := firstContent(t.Context(), d, symbolList(t, longerList), log); err != nil {
		t.Fatal(err)
	}
	if i2, a2, j2 := content(t, d); i2 != i || a2 != a || j2 != j {
		t.Errorf("the second start changed %s %s %s to %s %s %s", i, a, j, i2, a2, j2)
	}
}

func TestFirstContentRefusesABadListAndTheNextStartRecovers(t *testing.T) {
	for name, tc := range map[string]struct{ list, want string }{
		"invalid":     {`{"markets": `, "unexpected end"},
		"empty file":  {``, "unexpected end"},
		"no market":   {`{}`, "empty"},
		"no entry":    {`{"markets": {"crypto": []}}`, "empty"},
		"no symbol":   {`{"markets": {"commodities": [{"symbol": "XAU/USD", "name": "Gold"}, {"symbol": " ", "name": "Silver"}]}}`, "no symbol or no name"},
		"no name":     {`{"markets": {"commodities": [{"symbol": "XAU/USD", "name": "Gold"}, {"symbol": "XAG/USD"}]}}`, "no symbol or no name"},
		"same symbol": {`{"markets": {"commodities": [{"symbol": "XAU/USD", "name": "Gold"}], "metals": [{"symbol": "XAU/USD", "name": "Gold"}]}}`, "listed twice"},
	} {
		t.Run(name, func(t *testing.T) {
			d := testutil.DB(t)
			log := slog.New(slog.DiscardHandler)
			err := firstContent(t.Context(), d, symbolList(t, tc.list), log)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			if i, a, j := content(t, d); i != "[]" || a != "[]" || j != "[]" {
				t.Errorf("the refused list wrote %s %s %s", i, a, j)
			}
			if err := firstContent(t.Context(), d, symbolList(t, goldList), log); err != nil {
				t.Fatal(err)
			}
			if i, a, _ := content(t, d); i != goldRow || a == "[]" {
				t.Errorf("the repaired list gave %s %s", i, a)
			}
		})
	}
}

// awaitServe fails the test when run returns or stalls before it serves.
func awaitServe(t *testing.T, served <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-served:
	case err := <-done:
		t.Fatalf("run returned before serving: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("run never served")
	}
}

func TestShutdownEndsAnOpenStreamBeforeThePoolCloses(t *testing.T) {
	var rec recorder
	var passes atomic.Int32
	served := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	addr := freeAddr(t)
	p := testPlane(addr, &rec, &passes, served)
	// Like the event stream, the handler ends when the streams stop or its request context ends.
	stop := make(chan struct{})
	p.stopStreams = func() { close(stop) }
	p.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-stop:
		case <-r.Context().Done():
		}
		rec.add("stream returned")
	})
	done := make(chan error, 1)
	go func() { done <- run(ctx, p) }()
	awaitServe(t, served, done)
	// The client keeps the body open, so only the server side can end the request.
	resp, err := http.Get("http://" + addr + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second): // well inside the 5 s Shutdown timeout
		t.Fatal("run did not return while a stream was open")
	}
	ev := rec.list()
	if s, c := slices.Index(ev, "stream returned"), slices.Index(ev, "pool closed"); s < 0 || c < s {
		t.Fatalf("the stream handler must return before the pool closes: %q", ev)
	}
}

func TestShutdownStoresTheCostOfAnOpenVoiceAnswer(t *testing.T) {
	double := &testutil.VoiceDouble{Answers: [][]testutil.VoiceEvent{{testutil.Created, testutil.Said("Oil")}}}
	provider, stopProvider := double.Start()
	defer stopProvider()
	store := testutil.DB(t)
	if _, _, err := settings.Write(t.Context(), store, settings.FromAPI, map[string]any{settings.InworldKey: testutil.VoiceKey}, nil); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	cfg := api.Config{VoiceTransport: provider}
	configureChat(&cfg, store, "", log)
	srv := api.New(cfg, queue.NewDB(store), log)
	var rec recorder
	var passes atomic.Int32
	served, done := make(chan struct{}), make(chan error, 1)
	p := testPlane(freeAddr(t), &rec, &passes, served)
	p.handler, p.stopStreams, p.waitSession = srv.Handler(), srv.StopStreams, srv.WaitVoice
	var rows string
	p.close = func() {
		if err := store.QueryRow(`SELECT group_concat(concat_ws(' ', model, estimated), ', ' ORDER BY id) FROM model_spend`).Scan(&rows); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- run(ctx, p) }()
	awaitServe(t, served, done)

	conn, _, err := websocket.Dial(t.Context(), "ws://"+p.addr+"/api/v1/voice", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"start","sampleRate":16000,"page":"desk","tz":"UTC"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := conn.Read(t.Context()); err != nil || string(ready) != `{"type":"ready"}` {
		t.Fatalf("%s, %v", ready, err)
	}
	double.Out <- testutil.VoiceEvent{"type": runtime.Transcript, "transcript": "Is oil up?"}
	for i := 0; double.Count("response.create") == 0; i++ {
		if i == 1000 {
			t.Fatal("no response started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopped := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if took := time.Since(stopped); took > 5*time.Second {
		t.Errorf("the stop took %v", took)
	}
	if want := spend.VoiceListening + " 1, gpt-5.4-mini 1, " + spend.VoiceSpeaking + " 1"; rows != want {
		t.Errorf("rows before the database closes: %s, want %s", rows, want)
	}
}

// A worker completion in flight at shutdown keeps a live context and finishes before the pool closes.
func TestShutdownDrainsAnInFlightRequestBeforeThePoolCloses(t *testing.T) {
	var rec recorder
	var passes atomic.Int32
	served := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	addr := freeAddr(t)
	p := testPlane(addr, &rec, &passes, served)
	entered, release := make(chan struct{}), make(chan struct{})
	shutdownStarted := make(chan struct{})
	p.stopStreams = func() { close(shutdownStarted) }
	p.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		if r.Context().Err() != nil {
			rec.add("request cancelled")
		}
		rec.add("request finished")
		w.WriteHeader(http.StatusNoContent)
	})
	done := make(chan error, 1)
	go func() { done <- run(ctx, p) }()
	awaitServe(t, served, done)
	status := make(chan int, 1)
	go func() {
		resp, err := http.Post("http://"+addr+"/runtime/complete", "application/json", nil)
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	select {
	case <-entered:
	case got := <-status:
		t.Fatalf("the request never reached the handler, status %d", got)
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached the handler")
	}
	cancel()
	select {
	case <-shutdownStarted: // Shutdown has started and is waiting on the request
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown never started")
	}
	close(release)
	if got := <-status; got != http.StatusNoContent {
		t.Fatalf("the in-flight request must complete during shutdown, got status %d", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ev := rec.list()
	if slices.Contains(ev, "request cancelled") {
		t.Fatalf("shutdown must not cancel an in-flight request: %q", ev)
	}
	if f, c := slices.Index(ev, "request finished"), slices.Index(ev, "pool closed"); f < 0 || c < f {
		t.Fatalf("the request must finish before the pool closes: %q", ev)
	}
}

func TestShutdownStopsLoopsBeforeThePoolClosesAndThePortIsReusable(t *testing.T) {
	addr := freeAddr(t)
	for i := range 2 {
		var rec recorder
		var passes atomic.Int32
		served := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- run(ctx, testPlane(addr, &rec, &passes, served)) }()
		select {
		case <-served:
		case err := <-done:
			t.Fatalf("run %d did not bind %s: %v", i+1, addr, err)
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d never served", i+1)
		}
		resp, err := http.Get("http://" + addr + "/")
		if err != nil {
			t.Fatalf("run %d does not answer: %v", i+1, err)
		}
		resp.Body.Close()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		ev := rec.list()
		closed := slices.Index(ev, "pool closed")
		for _, loop := range []string{"reaper returned", "deliver returned", "candles returned", "news returned", "cycles returned", "monitor returned", "reviews returned", "alpaca returned", "prices returned"} {
			if j := slices.Index(ev, loop); j < 0 || closed < j {
				t.Fatalf("%s must come before the pool closes: %q", loop, ev)
			}
		}
	}
}
