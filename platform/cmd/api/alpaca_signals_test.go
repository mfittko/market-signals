package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func okAnswer(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func addAlpaca(t *testing.T, d *sql.DB, ticker, kind string) {
	t.Helper()
	in := marketdata.Instrument{Symbol: "ALP/" + ticker, Name: ticker, Market: map[string]string{"etf": "funds", "stock": "stocks"}[kind],
		Source: marketdata.SourceAlpaca, ProviderSymbol: ticker, Kind: kind}
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error { return marketdata.AddInstrument(t.Context(), tx, in) }); err != nil {
		t.Fatal(err)
	}
}

// twoFlips are bars of five minutes. The bar that ends at start is a buy flip, and the last one is a sell flip. Between them
// are as many bars without a move as flat says.
func twoFlips(start time.Time, flat int) (out []marketdata.Candle) {
	price := 1000.0
	for i := -500; i <= flat; i++ {
		open := price
		switch {
		case i == -1:
			price += 5
		case i == flat:
			price -= 20
		case i < 0:
			price -= 0.25
		}
		out = append(out, marketdata.Candle{Time: start.Add(time.Duration(i) * 5 * time.Minute), Open: open, High: max(open, price) + 0.125,
			Low: min(open, price) - 0.125, Close: price, Volume: 1, Complete: true})
	}
	return out
}

// Each answer of the filter takes almost the 90 seconds of its limit, so the flips of 20 stocks fill each cycle. The message
// and the bot step of oanda come at the same time as without these stocks. With a stop, the last cycle ran 20 minutes before
// the start, and the buy flips belong to a bucket that the program catches up on. The sell flips belong to the second cycle.
func TestTwentySlowFlipsOfAlpacaDelayNothingOfOanda(t *testing.T) {
	const slow = 89 * time.Second
	regular, afterStop := []string{"3m19s 1", "8m19s 2"}, []string{"2m50s 1", "8m19s 2"}
	for _, c := range []struct {
		stocks   int
		stop     bool
		want     []string
		messages int // the least number of messages of the stocks
	}{{0, false, regular, 0}, {20, false, regular, 4}, {0, true, afterStop, 0}, {20, true, afterStop, 4}} {
		synctest.Test(t, func(t *testing.T) {
			d, start, log := testutil.DB(t), time.Now(), slog.New(slog.DiscardHandler)
			stocks, flips, flat := c.stocks, start, 0
			if c.stop {
				flips, flat = start.Add(-5*time.Minute), 1
				if _, err := d.Exec(`INSERT INTO cycle_cursor (granularity, minutes, bucket, started_at, finished_at, outcome) VALUES ('M5', 5, ?, ?, ?, 'ok')`,
					scheduler.Bucket(start, 5)-4, db.TS(start.Add(-19*time.Minute)), db.TS(start.Add(-18*time.Minute))); err != nil {
					t.Fatal(err)
				}
			}
			watchers := []string{"A/USD|M5"}
			for i := range stocks {
				ticker := "T" + string(rune('A'+i))
				addAlpaca(t, d, ticker, "stock")
				watchers = append(watchers, "ALP/"+ticker+"|M5")
			}
			if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"watchers": strings.Join(watchers, ","),
				"PUSHOVER_ENABLED": true, "provider": "openai", "OPENAI_API_KEY": "test-key"}, nil); err != nil {
				t.Fatal(err)
			}
			for _, pair := range watchers {
				if _, err := marketdata.Upsert(t.Context(), d, strings.TrimSuffix(pair, "|M5"), "M5", twoFlips(flips, flat)); err != nil {
					t.Fatal(err)
				}
			}
			gw := runtime.NewGateway(storeSource(d), log)
			gw.Record = api.RecordSpend(d)
			gw.HTTP = &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
				select {
				case <-time.After(slow):
					return okAnswer(`{"choices":[{"message":{"role":"assistant","content":"{\"alert\":true,\"reason\":\"ok\"}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			})}
			hooks := cycleHooks(queue.NewDB(d), gw, &runtime.LLM{GW: gw}, "", time.UTC, log, new(sync.Map))
			count := func(q string) (n int) {
				if err := d.QueryRow(q).Scan(&n); err != nil {
					t.Error(err)
				}
				return n
			}
			var got []string // the time of each bot step that can decide and the messages of oanda until then
			for i, h := range hooks {
				hooks[i].Run = func(ctx context.Context, c scheduler.Cycle) error {
					if h.Name == "bot" && c.End.After(c.At) {
						got = append(got, fmt.Sprint(time.Since(start), " ", count(`SELECT count(*) FROM alert_deliveries WHERE event->>'$.instrument' = 'A/USD'`)))
					}
					return h.Run(ctx, c)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				(&scheduler.Runner{DB: d, Hooks: hooks, Log: log}).Run(ctx)
			}()
			time.Sleep(11*time.Minute + 40*time.Second) // the second cycle has ended, and the third one starts at 11m50s
			cancel()
			<-done
			// the cycles start at 1m50s and 6m50s, and the flip of oanda itself needs one answer. After a stop, the older buckets
			// run from 50s on, where the buy flip of oanda needs one answer, so the current bucket starts at 2m50s. It has no new
			// flip of oanda, and the stocks must end in time for the cycle at 6m50s
			if !slices.Equal(got, c.want) {
				t.Errorf("beside %d stocks, after a stop %v: bot steps and messages %q, want %q", stocks, c.stop, got, c.want)
			}
			if n := count(`SELECT count(*) FROM alert_deliveries WHERE event->>'$.instrument' LIKE 'ALP/%'`); n < c.messages || stocks == 0 && n > 0 {
				t.Errorf("%d messages of %d stocks, want at least %d", n, stocks, c.messages)
			}
		})
	}
}

// Five failed calls in a row open a breaker. Those of the filter and of the bots of Alpaca open only their own ones.
func TestFailedCallsOfAlpacaLeaveTheFilterAndTheBotsOfOandaOpen(t *testing.T) {
	r, watchers, bots := newFlipRig(t, map[string]any{"provider": "openai"}), "A/USD|M5", map[string]any{}
	start := flipStart.Add(500 * 5 * time.Minute) // the newest flip of the rig ends here
	for _, ticker := range []string{"TA", "TB", "TC", "TD", "TE"} {
		addAlpaca(t, r.d, ticker, "stock")
		if _, err := marketdata.Upsert(t.Context(), r.d, "ALP/"+ticker, "M5", twoFlips(start, 0)); err != nil {
			t.Fatal(err)
		}
		watchers += ",ALP/" + ticker + "|M5"
		bots["ALP/"+ticker+"|M5"] = map[string]any{"enabled": true, "strategyName": "trend"}
	}
	r.set(t, settings.FromAPI, map[string]any{"watchers": watchers})
	run := func(name string) int {
		t.Helper()
		h := r.hooks[slices.IndexFunc(r.hooks, func(h scheduler.Hook) bool { return h.Name == name })]
		if err := h.Run(t.Context(), scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5), Start: start, End: start.Add(5 * time.Minute), At: start}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r.answer(http.StatusOK)
	}
	r.answer(http.StatusInternalServerError)
	failed := run("alpaca_flips")
	if asked := run("flips") - failed; failed < 5 || asked != 1 {
		t.Errorf("%d failed calls of Alpaca, then %d of oanda, want at least 5 and 1", failed, asked)
	}
	if n := countRows(t, r.d, `SELECT count(*) FROM signals WHERE instrument = 'A/USD' AND verdict = 'alert' AND reason = 'volume'`); n != 1 {
		t.Errorf("%d flips of oanda with the answer of the filter, want 1", n)
	}

	t.Chdir("../..") // the path of the spreads file starts in platform/
	if err := ledger.Seed(t.Context(), r.d, 1000, flipStart); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Exec(`INSERT INTO strategies (name, version, prompt, created_by, created_at, active, archived, dedicated) VALUES ('trend', 1, 'rules', 'test', ?, true, false, false)`, db.TS(flipStart)); err != nil {
		t.Fatal(err)
	}
	r.set(t, settings.FromAPI, map[string]any{"bot": map[string]any{"bots": bots}})
	r.set(t, settings.FromOperator, map[string]any{settings.BotModelCalls: true})
	before := r.answer(http.StatusInternalServerError)
	if failed := run("alpaca_bot") - before; failed < 5 {
		t.Errorf("%d failed calls of the bots of Alpaca, want at least 5", failed)
	}
	if _, err := r.bot.Complete(t.Context(), []map[string]any{{"role": "user", "content": "x"}}); err != nil {
		t.Errorf("the model of the bots of oanda: %v", err)
	}
}

// sentTo is an adapter that keeps the instrument and the bar of each message.
type sentTo []string

func (*sentTo) Name() string { return alert.PushoverName }
func (s *sentTo) Send(_ context.Context, ev alert.Event) error {
	*s = append(*s, ev.Instrument+" "+ev.BarTime.UTC().Format("01-02 15:04"))
	return nil
}

// fallAndJump is the price at the end of a bar of five minutes. It falls and jumps up once, in the bar from 16:00 on.
func fallAndJump(end time.Time) float64 {
	price := 900 - 0.05*end.Sub(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)).Minutes()/5
	if end.After(time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)) {
		price += 20
	}
	return price
}

// The keeper, the steps of a cycle and the sending of the messages run over the short session of 2026-12-24, which ends at
// 18:00 UTC. The alerts of a fund and of a stock are switched on at its start, with OANDA on or off.
func TestAWatchedFundAndStockGiveOneMessagePerFlip(t *testing.T) {
	for _, off := range []bool{false, true} {
		r := newFlipRig(t, map[string]any{"provider": "openai", settings.OandaOff: off})
		addAlpaca(t, r.d, "SPY", "etf")
		addAlpaca(t, r.d, "AAPL", "stock")
		r.set(t, settings.FromAPI, map[string]any{"watchers": "A/USD|M5,ALP/SPY|M5,ALP/AAPL|M5"})
		var now time.Time
		service := chatTransport(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			from, err := time.Parse(time.RFC3339, q.Get("start"))
			if err != nil || q.Get("timeframe") != "5Min" {
				return nil, fmt.Errorf("unexpected request %s: %w", req.URL, err)
			}
			var bars []string
			for at := from; at.Before(now); at = at.Add(5 * time.Minute) {
				open, end := fallAndJump(at), fallAndJump(at.Add(5*time.Minute))
				bars = append(bars, fmt.Sprintf(`{"t":%q,"o":%.2f,"h":%.2f,"l":%.2f,"c":%.2f,"v":7}`, at.Format(time.RFC3339), open, max(open, end)+0.05, min(open, end)-0.05, end))
			}
			return okAnswer(fmt.Sprintf(`{"bars":{%q:[%s]},"next_page_token":null}`, q.Get("symbols"), strings.Join(bars, ","))), nil
		})
		key := func(context.Context) (string, string, error) { return "test-id", "test-key", nil }
		oanda := &barSource{id: marketdata.SourceOanda, price: func(time.Time) float64 { return 0 }}
		k, _ := sourceKeeper(r.d, func() time.Time { return now }, oanda, marketdata.NewAlpacaSource(key, service, slog.New(slog.DiscardHandler)))
		var sent sentTo
		sender := &alert.Dispatcher{DB: r.d, Adapters: []alert.Adapter{&sent}, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}
		for start := at(t, "2026-12-24 14:30:00"); !start.After(at(t, "2026-12-24 18:05:00")); start = start.Add(5 * time.Minute) {
			now = start.Add(5 * time.Second)
			oanda.now = now
			if err := k.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			now = start.Add(110 * time.Second)
			for _, h := range r.hooks {
				if err := h.Run(t.Context(), scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5), Start: start, End: start.Add(5 * time.Minute), At: now}); err != nil {
					t.Fatalf("%s at %s: %v", h.Name, start, err)
				}
			}
			if _, err := r.d.Exec(`UPDATE alert_deliveries SET next_attempt_at = ? WHERE status = 'pending'`, db.TS(now)); err != nil { // the insert took the wall clock
				t.Fatal(err)
			}
			if err := sender.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if want := []string{"ALP/AAPL 12-24 16:00", "ALP/SPY 12-24 16:00"}; !slices.Equal(sent, want) {
			t.Errorf("OANDA off %v: messages %q, want %q", off, sent, want)
		}
		if n := r.answer(http.StatusOK); n != 2 {
			t.Errorf("OANDA off %v: %d requests to the filter, want 2", off, n)
		}
		if n := countRows(t, r.d, `SELECT count(*) FROM signals WHERE instrument LIKE 'ALP/%' AND signal = 'buy' AND verdict = 'alert' AND reason = 'volume' AND notified = 1`); n != 2 || countRows(t, r.d, `SELECT count(*) FROM signals`) != n {
			t.Errorf("OANDA off %v: %d signals of this flip, want 2 and no other", off, n)
		}
	}
}

// The last two bars have 20 times the volume of the others, as at the opening of a session.
func TestABusyOpeningOfAlpacaIsNoVolumeImpulse(t *testing.T) {
	r := newFlipRig(t, map[string]any{"provider": "none"})
	addAlpaca(t, r.d, "SPY", "etf")
	r.set(t, settings.FromAPI, map[string]any{"watchers": "A/USD|M1,ALP/SPY|M1"})
	start, price := flipStart.Add(600*time.Minute), 1000.0
	var bars []marketdata.Candle
	for i := 500; i > 0; i-- {
		open, volume := price, 1.0
		price -= 0.25
		if i <= 2 {
			price, volume = open+0.125, 20
		}
		bars = append(bars, marketdata.Candle{Time: start.Add(-time.Duration(i) * time.Minute), Open: open, High: max(open, price) + 0.125, Low: min(open, price) - 0.125, Close: price, Volume: volume, Complete: true})
	}
	for _, inst := range []string{"A/USD", "ALP/SPY"} {
		if _, err := marketdata.Upsert(t.Context(), r.d, inst, "M1", bars); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range r.hooks {
		if err := h.Run(t.Context(), scheduler.Cycle{Granularity: "M1", Minutes: 1, Bucket: scheduler.Bucket(start, 1), Start: start, End: start.Add(time.Minute), At: start.Add(50 * time.Second)}); err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
	}
	if n := countRows(t, r.d, `SELECT count(*) FROM signals WHERE instrument = 'A/USD' AND kind = 'volume-impulse'`); n != 1 {
		t.Errorf("%d impulses of oanda, want 1, else this test proves nothing", n)
	}
	if n := countRows(t, r.d, `SELECT (SELECT count(*) FROM signals WHERE instrument = 'ALP/SPY') + (SELECT count(*) FROM watches WHERE instrument = 'ALP/SPY')`); n != 0 {
		t.Errorf("%d signals and watches of the fund, want none", n)
	}
}
