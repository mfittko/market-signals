package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// botFlipNow is a minute into the M5 bucket whose last completed bar is bar 518 of eventStore, the sell flip.
var botFlipNow = eventBar(519).Add(time.Minute)

const botOpen = `{"action":"open","side":"short","notional":5000,"stop":110,"target":null,"reasoning":"flip"}`

// lockedBuffer is a log sink the runner goroutine writes while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// botRig is an eventStore with a 1000 paper book, the active strategy trend, an enabled WTICO/USD|M5 bot,
// botModelCalls on and a counting fake model that answers reply.
type botRig struct {
	t       *testing.T
	st      *queue.Store
	calls   atomic.Int32
	reply   string
	llm     *runtime.LLM
	logs    lockedBuffer
	skips   sync.Map
	spreads string
	now     time.Time
}

func newBotRig(t *testing.T, reply string) *botRig {
	t.Helper()
	r := &botRig{t: t, st: eventStore(t), reply: reply, now: botFlipNow}
	if err := ledger.Seed(t.Context(), r.st.DB, 1000, eventStart); err != nil {
		t.Fatal(err)
	}
	r.strategy("")
	r.write(settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5", "bot": map[string]any{"bots": map[string]any{
		"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}})
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: true})
	r.spreads = filepath.Join(t.TempDir(), "spreads.json")
	if err := os.WriteFile(r.spreads, []byte(`{"WTICO/USD":0.04}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.calls.Add(1)
		if r.reply == "" { // a model that never answers
			io.Copy(io.Discard, req.Body) // the server sees the client go away only after the body is read
			<-req.Context().Done()
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`, r.reply)
	}))
	t.Cleanup(srv.Close)
	gw := runtime.NewGateway(func(context.Context) (runtime.ProviderConfig, error) {
		return runtime.ProviderConfig{Configured: true, BaseURL: srv.URL, APIKey: "test", Model: "m"}, nil
	}, nil)
	gw.Record = RecordSpend(r.st.DB)
	r.llm = &runtime.LLM{GW: gw}
	return r
}

func (r *botRig) write(o settings.Origin, patch map[string]any) {
	r.t.Helper()
	if _, _, err := settings.Write(r.t.Context(), r.st.DB, o, patch, nil); err != nil {
		r.t.Fatal(err)
	}
}

// strategy makes version 1 of trend, scoped to instruments when it is not empty, the active one.
func (r *botRig) strategy(instruments string) {
	r.t.Helper()
	var scope any
	if instruments != "" {
		scope = instruments
	}
	r.exec(`DELETE FROM strategies; INSERT INTO strategies (name,version,prompt,instruments,created_by,created_at,active,archived,dedicated)
		VALUES ('trend',1,'rules',?,'test',?,true,false,false)`, scope, db.TS(eventStart))
}

func (r *botRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.st.DB.Exec(q, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *botRig) count(q string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.st.DB.QueryRow(q, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *botRig) hook() scheduler.Hook {
	return BotHook(r.st, r.llm, slog.New(slog.NewTextHandler(&r.logs, nil)), &r.skips, r.spreads, time.Second, func() time.Time { return r.now })
}

// lastSkip is the JSON of lastSkip of pair in the health answer of a new server that reads skips.
func (r *botRig) lastSkip(skips *sync.Map, pair string) string {
	r.t.Helper()
	req := httptest.NewRequest("GET", "http://localhost/api/v1/health", nil)
	req.RemoteAddr = "127.0.0.1:1" // another address gets a short answer
	w := httptest.NewRecorder()
	New(Config{BotSkips: skips}, r.st, slog.New(slog.DiscardHandler)).Handler().ServeHTTP(w, req)
	var out struct {
		Bots []struct {
			Combo    string
			LastSkip json.RawMessage
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		r.t.Fatalf("health: %d %v %s", w.Code, err, w.Body)
	}
	for _, b := range out.Bots {
		if b.Combo == pair {
			return string(b.LastSkip)
		}
	}
	r.t.Fatalf("health lists no %s: %s", pair, w.Body)
	return ""
}

// skipOf is the JSON of a skip in the health answer.
func skipOf(bar time.Time, reason string) string {
	return fmt.Sprintf(`{"bar":%q,"reason":%q}`, bar.UTC().Format(time.RFC3339), reason)
}

// cycle is the M5 bucket of r.now, ticked at r.now.
func (r *botRig) cycle() scheduler.Cycle {
	start := r.now.Truncate(5 * time.Minute)
	return scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute), At: r.now}
}

// run runs the hook once for the M5 bucket of r.now.
func (r *botRig) run() error {
	return r.hook().Run(r.t.Context(), r.cycle())
}

// writerFunc is a log sink that acts on each log line.
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// tick runs one runner tick at r.now with the hook and waits for its cycles.
func (r *botRig) tick() {
	r.t.Helper()
	runner := scheduler.Runner{DB: r.st.DB, Log: slog.New(slog.NewTextHandler(&r.logs, nil)), Hooks: []scheduler.Hook{r.hook()}, Now: func() time.Time { return r.now }}
	if err := runner.Tick(r.t.Context(), r.now); err != nil {
		r.t.Fatal(err)
	}
	runner.Wait()
}

// openPosition opens a long WTICO/USD M5 position at the close of bar i, with the stop at stop.
func (r *botRig) openPosition(i int, stop float64) {
	r.t.Helper()
	m5 := "M5"
	price := 100 + 0.01*float64(i)
	if _, err := ledger.Open(r.t.Context(), r.st.DB, fmt.Sprint("seed:", i), ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5,
		Side: "long", Price: price, Notional: 100, Leverage: 10, Stop: stop}, eventBar(i+1)); err != nil {
		r.t.Fatal(err)
	}
}

var botTables = []string{"ledger_journal", "ledger_requests", "ledger_positions", "snapshots", "runs", "model_spend"}

func (r *botRig) rows() map[string]int {
	out := map[string]int{}
	for _, table := range botTables {
		out[table] = r.count("SELECT count(*) FROM " + table)
	}
	return out
}

func TestBotHookSkips(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		setup        func(r *botRig)
		settled      bool
	}{
		{"disabled", "disabled", func(r *botRig) {
			r.write(settings.FromAPI, map[string]any{"bot": map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": false}}}})
		}, false},
		// settings.Write refuses an enabled bot without its watcher, but an older store can hold one.
		{"unwatched", "not watched", func(r *botRig) { r.exec(`UPDATE settings SET value='"WTICO/USD|M1"' WHERE key='watchers'`) }, false},
		{"halted", "halted", func(r *botRig) { r.exec("UPDATE ledger_account SET halted=true") }, true},
		{"paused", "paused", func(r *botRig) { r.lose("loss", "M5") }, true},
		{"no event", "no event", func(r *botRig) { r.now = eventBar(511).Add(time.Minute) }, true},
		{"no strategy", "no strategy assigned to this bot", func(r *botRig) { r.exec("UPDATE strategies SET active=false") }, true},
		{"out of scope", "combo not in active strategy scope", func(r *botRig) { r.strategy("WTICO/USD|M1, EUR/USD|M5") }, true},
		{"paid calls off", "paid model calls are off", func(r *botRig) {
			r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: false})
		}, true},
		{"paid calls unset", "paid model calls are off", func(r *botRig) {
			r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: nil})
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBotRig(t, botOpen)
			c.setup(r)
			if err := r.run(); err != nil {
				t.Fatal(err)
			}
			if r.calls.Load() != 0 || r.count("SELECT count(*) FROM snapshots") != 0 || r.count("SELECT count(*) FROM runs") != 0 {
				t.Fatalf("a skip called the model %d times or wrote a snapshot", r.calls.Load())
			}
			if settled := r.count("SELECT count(*) FROM ledger_requests WHERE op='mark'") == 1; settled != c.settled {
				t.Fatalf("settled %v, want %v", settled, c.settled)
			}
			if logs := r.logs.String(); c.reason != "" && !strings.Contains(logs, "reason=\""+c.reason+"\"") && !strings.Contains(logs, "reason="+c.reason) {
				t.Fatalf("missing skip reason %q in %s", c.reason, logs)
			}
			if logs := r.logs.String(); c.reason != "not watched" && strings.Contains(logs, "not watched") {
				t.Fatalf("a watched combo logged not watched: %s", logs)
			}
			want := skipOf(eventBar(518), c.reason)
			if c.reason == "disabled" || c.reason == "no event" {
				want = "null"
			}
			if got := r.lastSkip(&r.skips, "WTICO/USD|M5"); got != want {
				t.Fatalf("lastSkip %s, want %s", got, want)
			}
		})
	}
}

func TestTheLastSkipOutlivesAChangedSettingAndEachNormalSkip(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: false})
	r.runDisabled(518, "paid model calls are off")
	want := skipOf(eventBar(518), "paid model calls are off")
	check := func(after string) {
		t.Helper()
		if got := r.lastSkip(&r.skips, "WTICO/USD|M5"); got != want {
			t.Errorf("after %s: lastSkip %s, want %s", after, got, want)
		}
	}
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: true})
	check("the switch")
	r.runDisabled(520, "no event")
	check("no event")
	r.runDisabled(530, "no stored bar")
	check("no stored bar")
	r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
	r.runDisabled(520, "disabled")
	check("disabled")
}

func TestADecidedBarIsNoSkippedBar(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: false})
	r.runDisabled(518, "paid model calls are off")
	r.write(settings.FromOperator, map[string]any{settings.BotModelCalls: true})
	if err := r.run(); err != nil || r.calls.Load() != 1 {
		t.Fatalf("the later run: %v calls=%d", err, r.calls.Load())
	}
	if got := r.lastSkip(&r.skips, "WTICO/USD|M5"); got != "null" {
		t.Errorf("decided after the skip: lastSkip %s", got)
	}
	r.exec(`INSERT INTO ledger_journal (at, action, reason, context) VALUES (?, 'pause', 'loss',
		'{"instrument":"WTICO/USD","granularity":"M5","loss":70,"limit":66.67,"startingBalance":1000}')`, db.TS(eventStart))
	r.runDisabled(518, "paused")
	if got := r.lastSkip(&r.skips, "WTICO/USD|M5"); got != "null" {
		t.Errorf("skipped after the decision: lastSkip %s", got)
	}
}

func TestARestartForgetsTheLastSkipUntilTheNextOne(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.exec("UPDATE strategies SET active=false")
	const reason = "no strategy assigned to this bot"
	r.runDisabled(518, reason)
	r.skips.Clear() // a new process starts with an empty map
	if got := r.lastSkip(&r.skips, "WTICO/USD|M5"); got != "null" {
		t.Errorf("after the restart: lastSkip %s", got)
	}
	r.runDisabled(519, reason)
	if got, want := r.lastSkip(&r.skips, "WTICO/USD|M5"), skipOf(eventBar(519), reason); got != want {
		t.Errorf("the next skip: lastSkip %s, want %s", got, want)
	}
}

// A strategy skip recovers once the strategy scope holds the combo: the next run of the event bar decides.
func TestBotHookStrategyRecovery(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.strategy("WTICO/USD|M1")
	if err := r.run(); err != nil || r.calls.Load() != 0 {
		t.Fatalf("out of scope: %v calls=%d", err, r.calls.Load())
	}
	r.strategy("WTICO/USD|M5")
	if err := r.run(); err != nil || r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
		t.Fatalf("recovery: %v calls=%d", err, r.calls.Load())
	}
}

// The step of oanda starts nothing for the bot of a fund, also with stored bars and an event. The bot of an instrument of oanda
// decides at the same bars, and the feed of its decision is the source of its instrument.
func TestBotHookStartsNothingForAFund(t *testing.T) {
	r := newBotRig(t, botOpen)
	addInstrument(t, r.st.DB, spy)
	r.exec(`INSERT INTO candles SELECT 'ALP/SPY', granularity, time, open, high, low, close, volume FROM candles`)
	on := map[string]any{"enabled": true, "strategyName": "trend"}
	for name, bot := range map[string]map[string]any{
		"an own entry": {"bots": map[string]any{"ALP/SPY|M5": on}},
		"a flat bot":   {"enabled": true, "watchers": "ALP/SPY|M5"},
	} {
		testutil.StoreSettings(t, r.st.DB, map[string]any{"watchers": "ALP/SPY|M5", "bot": bot})
		if err := r.run(); err != nil || r.calls.Load() != 0 || r.count("SELECT count(*) FROM snapshots") != 0 || r.count("SELECT count(*) FROM ledger_positions") != 0 {
			t.Fatalf("%s: %v calls=%d rows=%v", name, err, r.calls.Load(), r.rows())
		}
	}
	testutil.StoreSettings(t, r.st.DB, map[string]any{"watchers": "ALP/SPY|M5,WTICO/USD|M5", "bot": map[string]any{"bots": map[string]any{"ALP/SPY|M5": on, "WTICO/USD|M5": on}}})
	if err := r.run(); err != nil || r.calls.Load() != 1 || r.count("SELECT count(*) FROM snapshots") != 1 ||
		r.count("SELECT count(*) FROM snapshots WHERE instrument='WTICO/USD' AND payload->>'$.feed'='oanda'") != 1 {
		t.Fatalf("a market of today: %v calls=%d rows=%v", err, r.calls.Load(), r.rows())
	}
}

func TestBotHookDecidesAndBooks(t *testing.T) {
	for _, agents := range []int{0, 1} {
		t.Run(fmt.Sprint(agents, " agents"), func(t *testing.T) {
			r := newBotRig(t, botOpen)
			if agents == 0 {
				r.exec("DELETE FROM sessions; DELETE FROM agents")
			}
			for range 2 {
				if err := r.run(); err != nil {
					t.Fatal(err)
				}
			}
			// botConfig in scripts/portfolio.mjs: the margin is capped at riskPct 1 of the equity 1000, so 10 at leverage 10.
			if r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_journal WHERE action='decision'") != 1 ||
				r.count("SELECT count(*) FROM runs") != agents ||
				r.count("SELECT count(*) FROM ledger_positions WHERE side='short' AND notional=100 AND margin=10 AND closed_at IS NULL") != 1 ||
				r.count("SELECT count(*) FROM snapshots WHERE event='flip' AND payload->>'$.flip.signal'='sell'") != 1 ||
				r.count("SELECT count(*) FROM model_spend") != 1 {
				t.Fatalf("calls=%d rows=%v", r.calls.Load(), r.rows())
			}
		})
	}
}

// After an outage the runner catches up three buckets. Only the current bucket settles, and its replay fills the stop
// that a missed bar touched.
func TestBotHookCatchUp(t *testing.T) {
	r := newBotRig(t, `{"action":"hold","reasoning":"wait"}`)
	// Bars 514 to 517 reach down to 105.03; the first bar after the entry at the close of 514 is 515.
	r.openPosition(514, 105.05)
	last := scheduler.Bucket(eventBar(515), 5)
	r.exec(`INSERT INTO cycle_cursor (granularity, minutes, bucket, started_at, finished_at, outcome) VALUES ('M5',5,?,?,?,'ok')`,
		last, db.TS(eventBar(515)), db.TS(eventBar(515)))
	r.tick()
	if got := r.count("SELECT bucket FROM cycle_cursor WHERE granularity='M5' AND outcome='ok'"); got != int(last)+4 {
		t.Fatalf("cursor at %d, want %d", got, last+4)
	}
	key := queue.PaperDecisionKey("WTICO/USD", "M5", eventBar(518))
	if r.count("SELECT count(*) FROM ledger_requests WHERE op='mark'") != 1 ||
		r.count("SELECT count(*) FROM ledger_requests WHERE op='mark' AND idempotency_key=?", key+":mark") != 1 ||
		r.count("SELECT count(*) FROM ledger_trades WHERE close_price=105.05 AND close_time<?", db.TS(eventBar(518))) != 1 ||
		r.calls.Load() != 1 {
		t.Fatalf("calls=%d rows=%v", r.calls.Load(), r.rows())
	}
}

// A failure after the decision commit and a stop after the open commit each rerun the bucket without a second
// decision, position or model call.
func TestBotHookRerunAfterCrash(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.exec(`CREATE TRIGGER fail_open BEFORE INSERT ON ledger_requests WHEN NEW.op='open' BEGIN SELECT RAISE(ABORT,'open failed'); END`)
	r.tick()
	if r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_journal WHERE action='decision'") != 1 ||
		r.count("SELECT count(*) FROM ledger_positions") != 0 || r.count("SELECT count(*) FROM cycle_cursor WHERE outcome='hook_error'") != 1 {
		t.Fatalf("injected open failure: calls=%d rows=%v", r.calls.Load(), r.rows())
	}
	r.exec("DROP TRIGGER fail_open")
	for range 2 {
		r.exec("UPDATE cycle_cursor SET finished_at=NULL") // a crash before the finish write
		r.tick()
		if r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_journal WHERE action='decision'") != 1 ||
			r.count("SELECT count(*) FROM ledger_positions") != 1 || r.count("SELECT count(*) FROM cycle_cursor WHERE outcome='ok'") != 1 {
			t.Fatalf("rerun: calls=%d rows=%v", r.calls.Load(), r.rows())
		}
	}
}

// A cycle deadline that ends right after the decision commit still books the decision.
func TestBotHookBooksAfterTheCycleEnds(t *testing.T) {
	r := newBotRig(t, botOpen)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		if bytes.Contains(p, []byte("bot decided")) {
			cancel()
		}
		return len(p), nil
	}), nil))
	if err := BotHook(r.st, r.llm, log, &r.skips, r.spreads, time.Second, func() time.Time { return r.now }).Run(ctx, r.cycle()); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
		t.Fatalf("ctx %v calls=%d rows=%v", ctx.Err(), r.calls.Load(), r.rows())
	}
}

// The error of the first pair in sort order is returned, and the second pair still settles and decides.
func TestBotHookRunsEveryPairAfterAnError(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.write(settings.FromAPI, map[string]any{"watchers": "EUR/USD|M5,WTICO/USD|M5", "bot": map[string]any{"bots": map[string]any{
		"EUR/USD|M5":   map[string]any{"enabled": true, "strategyName": "trend"},
		"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}})
	if _, err := marketdata.Upsert(t.Context(), r.st.DB, "EUR/USD", "M5", []marketdata.Candle{{Time: eventBar(518), Open: 1, High: 1.1,
		Low: 0.9, Close: 1, Volume: 10, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	r.exec(`CREATE TRIGGER fail_eur BEFORE INSERT ON ledger_requests WHEN NEW.idempotency_key LIKE 'paper:EUR/USD:%'
		BEGIN SELECT RAISE(ABORT,'eur failed'); END`)
	err := r.run()
	if err == nil || !strings.Contains(err.Error(), "EUR/USD|M5: ") || !strings.Contains(r.logs.String(), "pair=EUR/USD|M5") {
		t.Fatalf("err %v logs %s", err, r.logs.String())
	}
	if r.count("SELECT count(*) FROM ledger_requests WHERE op='mark' AND idempotency_key LIKE 'paper:WTICO/USD:%'") != 1 ||
		r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
		t.Fatalf("calls=%d rows=%v", r.calls.Load(), r.rows())
	}
}

// With a short cycle deadline the model deadline ends first, so a model that never answers becomes a journaled hold.
func TestBotHookModelTimeoutEndsBeforeTheCycle(t *testing.T) {
	r := newBotRig(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), botWriteTime+botModelFloor+500*time.Millisecond)
	defer cancel()
	if err := BotHook(r.st, r.llm, slog.New(slog.NewTextHandler(&r.logs, nil)), &r.skips, r.spreads, time.Hour,
		func() time.Time { return r.now }).Run(ctx, r.cycle()); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil || r.count("SELECT count(*) FROM ledger_journal WHERE action='decision' AND reason LIKE '%model timeout%'") != 1 {
		t.Fatalf("ctx %v rows=%v", ctx.Err(), r.rows())
	}
}

func TestBotModelTimeout(t *testing.T) {
	far, farCancel := context.WithTimeout(t.Context(), time.Hour)
	defer farCancel()
	near, nearCancel := context.WithTimeout(t.Context(), botWriteTime)
	defer nearCancel()
	short, shortCancel := context.WithTimeout(t.Context(), botWriteTime+30*time.Second)
	defer shortCancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		want func(time.Duration) bool
	}{
		{"no deadline", t.Context(), func(d time.Duration) bool { return d == time.Minute }},
		{"far deadline", far, func(d time.Duration) bool { return d == time.Minute }},
		{"short deadline", short, func(d time.Duration) bool { return d > 29*time.Second && d <= 30*time.Second }},
		{"floor", near, func(d time.Duration) bool { return d == botModelFloor }},
	} {
		if got := botModelTimeout(c.ctx, time.Minute); !c.want(got) {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A position adverse by more than 1 % is a review event whose close books once; the rerun repeats nothing.
func TestBotHookReviewClosesOnce(t *testing.T) {
	r := newBotRig(t, `{"action":"close","positionId":1,"reasoning":"adverse"}`)
	r.openPosition(500, 90)
	// Bar 510 has no flip and no impulse. Its close 105.10 is 1.8 % below a long entry at 107.
	r.exec("UPDATE ledger_positions SET entry_price=107")
	r.now = eventBar(511).Add(time.Minute)
	for range 2 {
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
	}
	if r.calls.Load() != 1 || r.count("SELECT count(*) FROM snapshots WHERE event='review'") != 1 ||
		r.count("SELECT count(*) FROM ledger_trades") != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 0 {
		t.Fatalf("calls=%d rows=%v", r.calls.Load(), r.rows())
	}
}

// entry stores e as the bot entry of WTICO/USD|M5; nil removes the entry.
func (r *botRig) entry(e map[string]any) {
	r.t.Helper()
	bots := map[string]any{}
	if e != nil {
		bots["WTICO/USD|M5"] = e
	}
	r.write(settings.FromAPI, map[string]any{"bot": map[string]any{"bots": bots}})
}

// runDisabled runs the hook for bar i and fails when it decides, opens, or skips with another reason.
func (r *botRig) runDisabled(i int, reason string) {
	r.t.Helper()
	const opens = "SELECT count(*) FROM ledger_requests WHERE op='open'"
	calls, before, opened := r.calls.Load(), r.rows(), r.count(opens)
	r.now = eventBar(i + 1).Add(time.Minute)
	if err := r.run(); err != nil {
		r.t.Fatal(err)
	}
	after := r.rows()
	if r.calls.Load() != calls || r.count(opens) != opened || after["snapshots"] != before["snapshots"] ||
		after["runs"] != before["runs"] || after["model_spend"] != before["model_spend"] {
		r.t.Fatalf("a disabled or paused combo decided: calls=%d rows=%v, before calls=%d rows=%v", r.calls.Load(), after, calls, before)
	}
	lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	if last := strings.ReplaceAll(lines[len(lines)-1], `"`, ""); !strings.Contains(last, "reason="+reason+" ") && !strings.HasSuffix(last, "reason="+reason) {
		r.t.Fatalf("want skip reason %q, got %s", reason, last)
	}
}

// book lists the trades and the open positions of the ledger.
func (r *botRig) book() string {
	r.t.Helper()
	var s string
	if err := r.st.DB.QueryRow(`SELECT coalesce((SELECT group_concat(concat_ws(' ', side, close_price, close_time, realized, close_reason), ';')
			FROM ledger_trades), '') || '|' ||
		coalesce((SELECT group_concat(concat_ws(' ', side, stop, target, last_mark, last_mark_at), ';')
			FROM ledger_positions WHERE closed_at IS NULL), '')`).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// The enabled combo runs every bar; the disabled combo misses bars 506 to 517 and catches up at the event bar 518.
func TestBotHookDisabledSettlesLikeEnabled(t *testing.T) {
	for _, c := range []struct {
		name, position, want string
	}{
		// The highs rise by 0.01 a bar, so bar 510 is the first that reaches 105.195. Bars 511 to 517 stay near it.
		{"stop", "side='short', stop=105.195", "short 105.195 " + db.TS(eventBar(510)) + " "},
		{"target", "target=105.195", "long 105.195 " + db.TS(eventBar(510)) + " "},
		{"neither", "target=120", "|long 90.0 120.0 100.0 " + db.TS(eventBar(519))},
	} {
		t.Run(c.name, func(t *testing.T) {
			books := map[bool]string{}
			for _, enabled := range []bool{true, false} {
				r := newBotRig(t, `{"action":"hold","reasoning":"wait"}`)
				r.openPosition(505, 90)
				r.exec("UPDATE ledger_positions SET " + c.position)
				if enabled {
					for i := 506; i <= 518; i++ {
						r.now = eventBar(i + 1).Add(time.Minute)
						if err := r.run(); err != nil {
							t.Fatal(err)
						}
					}
					if r.count("SELECT count(*) FROM snapshots WHERE idem_key=?", queue.PaperDecisionKey("WTICO/USD", "M5", eventBar(518))) != 1 {
						t.Fatal("bar 518 is no event for the enabled combo")
					}
				} else {
					r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
					r.runDisabled(518, "disabled")
				}
				books[enabled] = r.book()
			}
			if books[false] != books[true] || !strings.HasPrefix(books[false], c.want) {
				t.Fatalf("disabled %q, enabled %q, want prefix %q", books[false], books[true], c.want)
			}
		})
	}
}

// A decision that was stored but not booked stays unbooked while the combo is disabled.
func TestBotHookDisabledBooksNoStoredDecision(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.openPosition(505, 90)
	r.exec(`CREATE TRIGGER fail_open BEFORE INSERT ON ledger_requests WHEN NEW.op='open' BEGIN SELECT RAISE(ABORT,'open failed'); END`)
	if err := r.run(); err == nil || r.count("SELECT count(*) FROM ledger_journal WHERE action='decision'") != 1 {
		t.Fatalf("no unbooked decision: %v rows=%v", err, r.rows())
	}
	r.exec("DROP TRIGGER fail_open")
	r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
	before := r.rows()
	r.runDisabled(518, "disabled")
	if after := r.rows(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("the rerun wrote %v, before %v", after, before)
	}
	r.entry(map[string]any{"enabled": true, "strategyName": "trend"})
	if err := r.run(); err != nil || r.count("SELECT count(*) FROM ledger_positions") != 2 {
		t.Fatalf("the enabled rerun did not book the decision: %v rows=%v", err, r.rows())
	}
}

func TestBotHookDisabledWithoutItsOwnPositionWritesNothing(t *testing.T) {
	for _, c := range []struct{ name, position string }{
		{"no position", ""},
		{"other timeframe", "granularity='M1'"},
		{"no timeframe", "granularity=NULL"},
		{"other instrument", "instrument='EUR/USD'"},
		{"closed", "closed_at=entry_time"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBotRig(t, botOpen)
			if c.position != "" {
				r.openPosition(505, 105.02) // the crash bar 518 reaches this stop
				r.exec("UPDATE ledger_positions SET " + c.position)
			}
			r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			rows, book := r.rows(), r.book()
			r.runDisabled(518, "disabled")
			if fmt.Sprint(r.rows()) != fmt.Sprint(rows) || r.book() != book {
				t.Fatalf("wrote %v %s, before %v %s", r.rows(), r.book(), rows, book)
			}
		})
	}
}

func TestBotHookSettlesAfterAConfigurationChange(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *botRig)
	}{
		{"entry removed", func(r *botRig) { r.entry(nil) }},
		{"strategy archived", func(r *botRig) {
			r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			r.exec("UPDATE strategies SET active=false, archived=true")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBotRig(t, botOpen)
			r.openPosition(513, 105.02) // only the crash bar 518 reaches the stop
			c.change(r)
			r.runDisabled(517, "disabled")
			if r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL AND last_mark=105.13 AND last_mark_at=?", db.TS(eventBar(518))) != 1 {
				t.Fatalf("bar 517 did not mark the position: %s", r.book())
			}
			r.runDisabled(518, "disabled")
			if r.count("SELECT count(*) FROM ledger_trades WHERE close_price=105.02 AND close_reason='stop'") != 1 {
				t.Fatalf("bar 518 did not close at the stop: %s", r.book())
			}
		})
	}
}

// Archiving keeps the active flag. Bar 518 is an event bar whose low reaches the stop of the open position.
func TestBotHookArchivedStrategyOpensNothing(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.openPosition(513, 105.02)
	r.exec("UPDATE strategies SET archived=true")
	r.runDisabled(518, "no strategy assigned to this bot")
	if logs := r.logs.String(); !strings.Contains(logs, "strategy=trend") {
		t.Fatalf("the log does not name the strategy: %s", logs)
	}
	if r.count("SELECT count(*) FROM ledger_trades WHERE close_price=105.02 AND close_reason='stop'") != 1 {
		t.Fatalf("the open position did not close at its stop: %s", r.book())
	}
}

// The crash bar costs about 0.5 % of the equity: over the limit of the entry, far below the 20 % default.
func TestBotHookDisabledReachesTheKillSwitch(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.openPosition(513, 90)
	r.entry(map[string]any{"enabled": false, "strategyName": "trend", "killSwitchDrawdownPct": 0.3})
	r.runDisabled(517, "disabled") // sets the peak equity
	if r.count("SELECT count(*) FROM ledger_account WHERE halted OR peak_equity IS NULL") != 0 {
		t.Fatal("the account is halted, or has no peak, before the loss")
	}
	r.runDisabled(518, "disabled")
	if r.count("SELECT count(*) FROM ledger_account WHERE halted") != 1 ||
		r.count("SELECT count(*) FROM ledger_journal WHERE action='halt' AND reason LIKE 'kill-switch: drawdown % > 0.3%'") != 1 {
		t.Fatalf("the loss did not halt the account: rows=%v", r.rows())
	}
}

func TestBotHookDisabledWaitsForTheBar(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.openPosition(513, 105.02)
	r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
	r.exec("UPDATE candles SET instrument='held' WHERE time=?", db.TS(eventBar(518)))
	rows, book := r.rows(), r.book()
	r.runDisabled(518, "no stored bar")
	if fmt.Sprint(r.rows()) != fmt.Sprint(rows) || r.book() != book {
		t.Fatalf("a missing bar wrote %v %s, before %v %s", r.rows(), r.book(), rows, book)
	}
	r.exec("UPDATE candles SET instrument='WTICO/USD' WHERE instrument='held'")
	r.runDisabled(518, "disabled")
	if r.count("SELECT count(*) FROM ledger_trades WHERE close_price=105.02 AND close_reason='stop'") != 1 {
		t.Fatalf("the stored bar did not close at the stop: %s", r.book())
	}
}

func TestBotHookDisabledReportsErrors(t *testing.T) {
	for name, breakIt := range map[string]string{
		"settle":         "CREATE TRIGGER fail_mark BEFORE INSERT ON ledger_requests WHEN NEW.op='mark' BEGIN SELECT RAISE(ABORT,'mark failed'); END",
		"position query": "ALTER TABLE ledger_positions RENAME TO hidden",
	} {
		t.Run(name, func(t *testing.T) {
			r := newBotRig(t, botOpen)
			r.openPosition(505, 90)
			r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			r.exec(breakIt)
			if err := r.run(); err == nil || !strings.Contains(r.logs.String(), "bot pair failed") {
				t.Fatalf("err %v logs %s", err, r.logs.String())
			}
		})
	}
}

// lose books a closed long of the combo that lost 100. The limit of a bot on the 1000 book is 66.67.
func (r *botRig) lose(key, gran string) {
	r.t.Helper()
	id, err := ledger.Open(r.t.Context(), r.st.DB, key, ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &gran, Side: "long",
		Price: 100, Notional: 1000, Leverage: 10, Stop: 1}, eventStart)
	if err == nil {
		err = ledger.Close(r.t.Context(), r.st.DB, key+":close", id, 90, "exit", eventStart)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// reopen closes the store and opens the same file again, as a restart does.
func (r *botRig) reopen() {
	r.t.Helper()
	var path string
	if err := r.st.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.DB.Close(); err != nil {
		r.t.Fatal(err)
	}
	d, err := db.Open(r.t.Context(), path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { d.Close() })
	r.st = queue.NewDB(d)
}

// Bar 518 is an event bar whose low reaches the stop at 105.02. The bot is paused at bar 517.
func TestBotHookPausedSettlesAndDecidesNothing(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprint("enabled ", enabled), func(t *testing.T) {
			r := newBotRig(t, botOpen)
			r.openPosition(513, 105.02)
			r.lose("loss", "M5")
			r.runDisabled(517, "paused")
			reason := "paused"
			if !enabled {
				r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
				reason = "disabled"
			}
			r.runDisabled(518, reason)
			if r.count("SELECT count(*) FROM ledger_trades WHERE close_price=105.02 AND close_reason='stop'") != 1 {
				t.Fatalf("the open position did not close at its stop: %s", r.book())
			}
			// Neither the switch, a changed setting nor a new strategy version ends the pause.
			r.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			r.entry(map[string]any{"enabled": true, "strategyName": "trend", "killSwitchDrawdownPct": 90.0})
			r.exec(`UPDATE strategies SET active=false; INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
				VALUES ('trend',2,'new rules','test',?,true,false,false)`, db.TS(eventStart))
			r.runDisabled(518, "paused")
			if r.count("SELECT count(*) FROM ledger_journal WHERE action='pause'") != 1 {
				t.Fatal("want one pause row")
			}
		})
	}
}

// The stop at bar 518 costs about 0.1, over the limit of 0.067 of this entry.
func TestBotHookDisabledIsPausedByItsLastPosition(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.openPosition(513, 105.02)
	r.entry(map[string]any{"enabled": false, "strategyName": "trend", "killSwitchDrawdownPct": 0.02})
	r.runDisabled(518, "disabled")
	if r.count("SELECT count(*) FROM ledger_journal WHERE action='pause'") != 1 {
		t.Fatalf("the disabled bot is not paused: %s", r.book())
	}
	r.entry(map[string]any{"enabled": true, "strategyName": "trend"})
	r.runDisabled(518, "paused")
}

// The process stops after the settle of the event bar and before its decision.
func TestBotHookPauseSurvivesARestart(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.lose("loss", "M5")
	if halted, err := r.st.SettlePaperBar(t.Context(), "WTICO/USD", "M5", eventBar(518), queue.PaperTerms{MaxPositions: 3}); err != nil || halted {
		t.Fatalf("settle: halted %t, %v", halted, err)
	}
	r.reopen()
	r.runDisabled(518, "paused")
	if r.count("SELECT count(*) FROM ledger_journal WHERE action='pause'") != 1 {
		t.Fatal("want one pause row")
	}
}

// The M1 bot of the instrument is paused, and the M5 bot decides.
func TestBotHookPauseLeavesOtherTimeframes(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.lose("loss", "M1")
	if _, err := ledger.MarkCombo(t.Context(), r.st.DB, "m1", "WTICO/USD", "M1", 100, 20, 3, eventBar(517), eventBar(518)); err != nil {
		t.Fatal(err)
	}
	if r.count("SELECT count(*) FROM ledger_journal WHERE action='pause' AND context->>'granularity'='M1'") != 1 {
		t.Fatal("the M1 bot is not paused")
	}
	if err := r.run(); err != nil || r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE granularity='M5' AND closed_at IS NULL") != 1 {
		t.Fatalf("the M5 bot: %v calls=%d rows=%v", err, r.calls.Load(), r.rows())
	}
}

func TestBotHookDecidesAfterAResume(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.lose("loss", "M5")
	r.runDisabled(517, "paused")
	id := int64(r.count("SELECT id FROM ledger_journal WHERE action='pause'"))
	if err := ledger.ResumePause(t.Context(), r.st.DB, id, eventBar(518)); err != nil {
		t.Fatal(err)
	}
	r.now = botFlipNow
	if err := r.run(); err != nil || r.calls.Load() != 1 || r.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
		t.Fatalf("after the resume: %v calls=%d rows=%v", err, r.calls.Load(), r.rows())
	}
}

func TestBotHookUnreadablePauseDecidesNothing(t *testing.T) {
	for _, c := range []struct {
		name, action string
		settled      bool
	}{
		{"resume without a trade ID", "resume", false},
		// The bar is already settled, so only the read of the hook meets this row.
		{"pause without numbers", "pause", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBotRig(t, botOpen)
			if c.settled {
				if _, err := r.st.SettlePaperBar(t.Context(), "WTICO/USD", "M5", eventBar(518), queue.PaperTerms{MaxPositions: 3}); err != nil {
					t.Fatal(err)
				}
			}
			r.exec(`INSERT INTO ledger_journal (at, action, context) VALUES (?, ?, '{"instrument":"WTICO/USD","granularity":"M5"}')`, db.TS(eventStart), c.action)
			before := r.rows()
			if err := r.run(); err == nil || !strings.Contains(r.logs.String(), "bot pair failed") {
				t.Fatalf("err %v logs %s", err, r.logs.String())
			}
			if after := r.rows(); r.calls.Load() != 0 || fmt.Sprint(after) != fmt.Sprint(before) {
				t.Fatalf("calls=%d rows=%v, before %v", r.calls.Load(), after, before)
			}
		})
	}
}

func TestBotHookErrors(t *testing.T) {
	r := newBotRig(t, botOpen)
	r.spreads = filepath.Join(t.TempDir(), "missing.json")
	if err := r.run(); err == nil || r.count("SELECT count(*) FROM ledger_requests") != 0 {
		t.Fatalf("a missing spreads file: %v", err)
	}
	r = newBotRig(t, botOpen)
	r.exec("DELETE FROM candles WHERE time=?", db.TS(eventBar(518)))
	if err := r.run(); err != nil || r.count("SELECT count(*) FROM ledger_requests") != 0 || !strings.Contains(r.logs.String(), "no stored bar") {
		t.Fatalf("a missing bar: %v %s", err, r.logs.String())
	}
	r.exec("ALTER TABLE settings RENAME TO hidden")
	if err := r.run(); err == nil {
		t.Fatal("a settings read error")
	}
}
