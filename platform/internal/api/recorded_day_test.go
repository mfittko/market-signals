package api

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// recordedDayFile holds the result of the day: the requests to the provider in their order, then the stored rows.
const recordedDayFile = "testdata/recorded_day.txt"

// dayStart is the first minute of the day. It lies in the past, because a paper snapshot refuses a bar of the future.
var dayStart = time.Date(2026, 3, 4, 13, 0, 0, 0, time.UTC)

// The day in minutes after dayStart. The market trades before dayClose and again from dayReopen on.
const (
	dayOutage, dayOutageEnd = 65, 75   // the provider answers 503
	dayGap, dayGapEnd       = 100, 120 // the provider leaves out the bars that start here
	dayClose, dayReopen     = 240, 540
	dayEnd                  = 560
)

// dayMarket is a made-up price in hundredths: it falls by slope per minute for half a period, then rises again.
type dayMarket struct {
	base, slope, period, shift int
	late                       bool // a request with a start time gets the bars of the gap
}

// dayMarkets are the only instruments that the result names.
var dayMarkets = map[string]dayMarket{
	"WTICO/USD": {base: 6000, slope: 4, period: 160, shift: 80, late: true},
	"XAU/USD":   {base: 260000, slope: 20, period: 200, shift: 30},
}

const dayInstruments = `('WTICO/USD','XAU/USD')`

func mod(a, n int) int { return ((a % n) + n) % n }

func (k dayMarket) price(m int) int {
	return k.base + k.slope*max(mod(m+k.shift, k.period)-k.period/2, k.period/2-mod(m+k.shift, k.period)) + mod(3*m, 4)
}

// bar is the provider row of the step minutes from minute m on.
func (k dayMarket) bar(m, step int, complete bool) string {
	open, end, volume := k.price(m), k.price(m+step), 0
	high, low := max(open, end), min(open, end)
	for i := m; i < m+step; i++ {
		high, low = max(high, k.price(i)+3+mod(7*i, 5)), min(low, k.price(i)-3-mod(5*i, 4))
		v := 10 + mod(i, 3)
		if i >= 40 && i < 50 || i >= 180 && i < 190 {
			v *= 5
		}
		volume += v
	}
	p := func(v int) string { return fmt.Sprintf("%d.%02d", v/100, v%100) }
	return fmt.Sprintf(`{"time":%q,"mid":{"o":%q,"h":%q,"l":%q,"c":%q},"bid":{"c":%q},"ask":{"c":%q},"volume":%d,"complete":%t}`,
		dayStart.Add(time.Duration(m)*time.Minute).Format(marketdata.EngineTime), p(open), p(high), p(low), p(end), p(end), p(end+1), volume, complete)
}

// dayProvider is the fake provider of the day. It keeps the clock time and the query of each request.
type dayProvider struct {
	now      func() time.Time
	mu       sync.Mutex
	requests []string
}

func (p *dayProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q, now := r.URL.Query(), int(p.now().Sub(dayStart)/time.Minute)
	k, known := dayMarkets[q.Get("instrument")]
	if known {
		p.mu.Lock()
		p.requests = append(p.requests, "request|"+p.now().Format("15:04")+"|"+r.URL.RawQuery)
		p.mu.Unlock()
	}
	bar, err := domain.GranularityDuration(q.Get("granularity"))
	count, countErr := strconv.Atoi(q.Get("count"))
	if !known || err != nil || countErr != nil {
		http.Error(w, "bad query", http.StatusBadRequest)
		return
	}
	if now >= dayOutage && now < dayOutageEnd {
		http.Error(w, "outage", http.StatusServiceUnavailable)
		return
	}
	step := int(bar / time.Minute)
	from, fromErr := time.Parse(time.RFC3339, q.Get("from"))
	var rows []string
	add := func(m int) {
		if m >= dayClose && m < dayReopen || m >= dayGap && m < dayGapEnd && !(k.late && fromErr == nil) {
			return
		}
		rows = append(rows, k.bar(m, step, m+step <= now))
	}
	if fromErr == nil {
		for m := int(from.Sub(dayStart) / time.Minute); m <= now && len(rows) < count; m += step {
			add(m)
		}
	} else {
		for m := now - mod(now, step); len(rows) < count; m -= step {
			add(m)
		}
		slices.Reverse(rows)
	}
	fmt.Fprintf(w, `{"candles":[%s]}`, strings.Join(rows, ","))
}

// replyFunc is a model that computes each reply when the request arrives.
type replyFunc func() string

func (f replyFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return (&fakeModel{reply: f()}).RoundTrip(r)
}

// dayKeeper creates the keeper of the day on the store d. url is the fake provider. It may add instruments and watched
// pairs, because the day writes no setting and no instrument after this call.
type dayKeeper func(t *testing.T, d *sql.DB, url string, now func() time.Time, log *slog.Logger, health *marketdata.FeedHealth) *marketdata.Keeper

func oandaKeeper(_ *testing.T, d *sql.DB, url string, now func() time.Time, log *slog.Logger, health *marketdata.FeedHealth) *marketdata.Keeper {
	return &marketdata.Keeper{Store: marketdata.PGStore{DB: d}, Client: &http.Client{Timeout: 25 * time.Second}, Log: log,
		BaseURL: url, Now: now, Pause: time.Nanosecond, Health: health}
}

// recordedDay runs the keeper of create, the flip step and the paper bot over the day and returns the result, one row
// per line. It holds only rows of dayMarkets, and no time of the machine clock and no ID.
func recordedDay(t *testing.T, create dayKeeper) string {
	t.Helper()
	ctx, d, log := t.Context(), testutil.DB(t), slog.New(slog.NewTextHandler(io.Discard, nil))
	st := queue.NewDB(d)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO instruments (symbol, name, market) VALUES ('WTICO/USD','WTI Oil','commodities'), ('XAU/USD','Gold','metals')`)
	exec(`INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES ('trend',1,'rules','test',?,true,false,false)`, db.TS(dayStart))
	if err := ledger.Seed(ctx, d, 1000, dayStart); err != nil {
		t.Fatal(err)
	}
	for origin, patch := range map[settings.Origin]map[string]any{
		settings.FromAPI: {"watchers": "WTICO/USD|M1,WTICO/USD|M5,XAU/USD|M5", "PUSHOVER_ENABLED": true,
			"provider": "openai", "OPENAI_BASE_URL": "http://model.test/v1", "OPENAI_API_KEY": "test-key", "model": "m",
			"bot": map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "trend"}}}},
		settings.FromOperator: {settings.BotModelCalls: true},
	} {
		if _, _, err := settings.Write(ctx, d, origin, patch, nil); err != nil {
			t.Fatal(err)
		}
	}
	spreads := filepath.Join(t.TempDir(), "spreads.json")
	if err := os.WriteFile(spreads, []byte(`{"WTICO/USD":0.04}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var clock atomic.Int64 // Unix seconds
	now := func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
	clock.Store(dayStart.Unix())
	provider := &dayProvider{now: now}
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)

	filter := runtime.NewGateway(nil, log)
	filter.Record, filter.HTTP = RecordSpend(d), &http.Client{Transport: replyFunc(func() string { return `{"alert":true,"reason":"ok"}` })}
	judge := &FlipJudge{DB: d, Gateway: filter, Claude: runtime.NewClaudeCode("", nil, log), Root: t.TempDir(), Zone: time.UTC, Log: log, Now: now}
	// The model closes the open position, else it opens in the direction of the newest signal.
	trader := runtime.NewLLM(runtime.LLMConfig{BaseURL: "http://model.test/v1", APIKey: "test-key", Model: "m", Record: RecordSpend(d)})
	trader.GW.(*runtime.Gateway).HTTP = &http.Client{Transport: replyFunc(func() string {
		var id int64
		if d.QueryRowContext(ctx, `SELECT id FROM ledger_positions WHERE closed_at IS NULL AND instrument IN `+dayInstruments).Scan(&id) == nil {
			return fmt.Sprintf(`{"action":"close","positionId":%d,"reasoning":"next event"}`, id)
		}
		var signal string
		var price float64
		if err := d.QueryRowContext(ctx, `SELECT signal, price FROM signals WHERE instrument='WTICO/USD' AND granularity='M5'
			ORDER BY time DESC, kind LIMIT 1`).Scan(&signal, &price); err != nil {
			return `{"action":"hold","reasoning":"no signal"}`
		}
		side, dir := "long", 1.0
		if signal == "sell" {
			side, dir = "short", -1
		}
		return fmt.Sprintf(`{"action":"open","side":%q,"notional":5000,"stop":%.2f,"target":%.2f,"reasoning":"signal"}`, side, price-dir*0.5, price+dir*0.8)
	})}

	keeper := create(t, d, srv.URL, now, log, &marketdata.FeedHealth{})
	hooks := []scheduler.Hook{alert.FlipHook(d, log, &alert.Notify{Judge: judge.Decide, Location: time.UTC}),
		BotHook(st, trader, log, spreads, time.Minute, now)}
	for m := range dayEnd {
		// At night only the minutes run in which the keeper may probe a closed market.
		if m >= dayClose+10 && m < dayReopen && m%15 != 1 {
			continue
		}
		at := dayStart.Add(time.Duration(m) * time.Minute)
		clock.Store(at.Add(5 * time.Second).Unix())
		if err := keeper.Tick(ctx); err != nil {
			t.Fatalf("keeper at %s: %v", at, err)
		}
		clock.Store(at.Add(50 * time.Second).Unix())
		for _, n := range []int{1, 5} {
			if m%n != 1%n {
				continue
			}
			start := at.Truncate(time.Duration(n) * time.Minute)
			c := scheduler.Cycle{Granularity: fmt.Sprint("M", n), Minutes: n, Bucket: scheduler.Bucket(start, n), Start: start,
				End: start.Add(time.Duration(n) * time.Minute), At: now()}
			for _, h := range hooks {
				if err := h.Run(ctx, c); err != nil {
					t.Fatalf("%s %s at %s: %v", h.Name, c.Granularity, at, err)
				}
			}
		}
	}

	for _, need := range [][2]string{
		{"flip", `signals WHERE kind='supertrend-flip' AND instrument`},
		{"impulse", `signals WHERE kind='volume-impulse' AND instrument`},
		{"message", `alert_deliveries WHERE event->>'$.instrument'`},
		{"bot decision", `ledger_journal j JOIN snapshots s ON s.idem_key=j.idempotency_key WHERE j.action='decision' AND s.instrument`},
		{"closed trade", `ledger_trades WHERE instrument`},
	} {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM `+need[1]+` IN `+dayInstruments).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Fatalf("the day is empty: it holds no %s", need[0])
		}
	}

	provider.mu.Lock()
	out := slices.Clone(provider.requests)
	provider.mu.Unlock()
	const candles = `SELECT instrument, granularity, time, open, high, low, close, volume, spread
		FROM candles LEFT JOIN candle_spreads USING (instrument, granularity, time) WHERE instrument IN ` + dayInstruments
	// The long history before the day is one line with its number of bars and its hash.
	history := dayRows(t, d, "candle", candles+` AND time < ? ORDER BY 1, 2, 3`, db.TS(dayStart))
	out = append(out, fmt.Sprintf("history|%d|%x", len(history), sha256.Sum256([]byte(strings.Join(history, "\n")))))
	out = append(out, dayRows(t, d, "candle", candles+` AND time >= ? ORDER BY 1, 2, 3`, db.TS(dayStart))...)
	out = append(out, dayRows(t, d, "signal", `SELECT kind, instrument, granularity, time, signal, price, win_rate, verdict, reason, notified
		FROM signals WHERE instrument IN `+dayInstruments+` ORDER BY 1, 2, 3, 4`)...)
	out = append(out, dayRows(t, d, "message", `SELECT alert_id, adapter, event->>'$.message', event->>'$.deepLink'
		FROM alert_deliveries WHERE event->>'$.instrument' IN `+dayInstruments+` ORDER BY 1, 2`)...)
	out = append(out, dayRows(t, d, "decision", `SELECT s.idem_key, s.event, s.payload->>'$.feed', s.payload->>'$.close',
		s.payload->>'$.flip.time', s.payload->>'$.flip.signal', s.payload->>'$.volumeImpulse.direction',
		j.context->>'$.outcome', j.context->>'$.proposal.action', j.context->>'$.proposal.side', j.context->>'$.proposal.notional',
		j.context->>'$.proposal.stop', j.context->>'$.proposal.target', j.context->>'$.blockedOpen.side', j.reason
		FROM snapshots s JOIN ledger_journal j ON j.idempotency_key=s.idem_key AND j.action='decision'
		WHERE s.instrument IN `+dayInstruments+` ORDER BY 1`)...)
	out = append(out, dayRows(t, d, "trade", `SELECT p.instrument, p.granularity, p.entry_time, p.side, p.notional, p.units, p.entry_price,
		p.leverage, p.margin, p.stop, p.target, t.close_time, t.close_price, t.close_reason, t.realized
		FROM ledger_positions p LEFT JOIN ledger_trades t ON t.position_id=p.id
		WHERE p.instrument IN `+dayInstruments+` ORDER BY 1, 2, 3`)...)
	return strings.Join(out, "\n")
}

// dayRows returns the rows of q as lines that start with name. A computed number is rounded to 8 decimals, so the last
// bits of a float cannot differ between processors.
func dayRows(t *testing.T, d *sql.DB, name, q string, args ...any) []string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		line := name
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				v = "-"
			case time.Time:
				v = db.TS(x)
			case float64:
				v = strconv.FormatFloat(indicator.ToFixed(x, 8), 'f', -1, 64)
			}
			line += "|" + strings.ReplaceAll(fmt.Sprint(v), "\n", `\n`)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// checkRecordedDay compares the day with the result file. After a difference it prints the whole result for the file.
func checkRecordedDay(t *testing.T, create dayKeeper) {
	t.Helper()
	got := recordedDay(t, create)
	want, err := os.ReadFile(recordedDayFile)
	if err == nil && strings.TrimRight(string(want), "\n") == got {
		return
	}
	fmt.Println("RECORDED-DAY-BEGIN")
	fmt.Println(got)
	fmt.Println("RECORDED-DAY-END")
	t.Fatalf("the day differs from %s (read error: %v)", recordedDayFile, err)
}

// The day has a normal session, an outage of the provider, a gap in the bars, a closed night and a reopening.
func TestRecordedDay(t *testing.T) {
	checkRecordedDay(t, oandaKeeper)
}
