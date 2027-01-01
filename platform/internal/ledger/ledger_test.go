package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
)

func f(v float64) *float64 { return &v }

func TestConsolePortfolio(t *testing.T) {
	d := setup(t, 1000)
	for i := 0; i < 51; i++ {
		id := mustOpen(t, d, fmt.Sprintf("open%d", i), OpenInput{Notional: 100, Price: 100, Leverage: 2, Stop: 95})
		if err := Close(ctx, d, fmt.Sprintf("close%d", i), id, 101, "exit", t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	// Local midnight falls between the first and second closes.
	now := t0.In(time.FixedZone("trader", -10*3600-60)).Add(time.Hour)
	view, err := ConsolePortfolio(ctx, d, now)
	if err != nil || view["realizedTotal"] != 51.0 || view["dayPnl"] != 50.0 || len(view["trades"].([]map[string]any)) != 50 ||
		view["tradeCount"] != int64(51) || view["winCount"] != int64(51) {
		t.Fatal(view, err)
	}
}

func TestConsolePortfolioNamesTheReasons(t *testing.T) {
	d := setup(t, 1000)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	decide := func(key, reason string) {
		t.Helper()
		_, err := d.ExecContext(ctx, `INSERT INTO ledger_journal (at, action, reason, idempotency_key)
			VALUES ('2026-01-05T10:00:00.000000Z', 'decision', NULLIF(?, ''), ?)`, reason, key)
		check(err)
	}
	open := func(key string) int64 {
		t.Helper()
		return mustOpen(t, d, key, OpenInput{Notional: 100, Price: 100, Leverage: 2, Stop: 95})
	}

	decide("a", "flip up")
	normal := open("a:open")
	check(Close(ctx, d, "stop-a", normal, 95, "stop", t0))

	decide("b", "breakout")
	parent := open("b:open")
	_, err := ClosePartial(ctx, d, "part", parent, 0.5, 101, "target", t0)
	check(err)

	decide("c", "momentum")
	decide("d", "momentum is gone")
	byBot := open("c:open")
	check(Close(ctx, d, "d:close", byBot, 101, "decision", t0))

	bare := open("e:open") // no decision row
	check(Close(ctx, d, "f:close", bare, 99, "decision", t0))
	decide("g", "")
	check(Close(ctx, d, "stop-g", open("g:open"), 95, "stop", t0))
	open("manual") // no decision key

	// The import writes this row for a position of the engine.
	imported := open("engine")
	_, err = d.ExecContext(ctx, `UPDATE ledger_journal SET action='import' WHERE action='open' AND position_id=?`, imported)
	check(err)

	view, err := ConsolePortfolio(ctx, d, t0)
	check(err)
	text := func(v any) string {
		switch s := v.(type) {
		case string:
			return s
		case *string:
			if s != nil {
				return *s
			}
		}
		return "none"
	}
	var got []string
	for _, tr := range view["trades"].([]map[string]any) {
		got = append(got, fmt.Sprintf("%v: %s, %s", tr["close_reason"], text(tr["open_reason"]), text(tr["close_decision"])))
	}
	want := []string{"stop: none, none", "decision: none, none", "decision: momentum, momentum is gone", "target: breakout, none", "stop: flip up, none"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trades %q, want %q", got, want)
	}
	got = nil
	for _, p := range view["positions"].([]map[string]any) {
		got = append(got, text(p["open_reason"]))
	}
	if want := []string{"breakout", "none", "none"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("positions %q, want %q", got, want)
	}
}

func TestConsolePortfolioCountsFromTheBalanceReset(t *testing.T) {
	d := setup(t, 1000)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	trade := func(key string, price float64) {
		t.Helper()
		id := mustOpen(t, d, key, OpenInput{Notional: 100, Price: 100, Leverage: 2, Stop: 95})
		check(Close(ctx, d, key+"-close", id, price, "exit", t0))
	}
	// Each case books one unit, so a trade realizes its price minus 100. old lists the trades newest first.
	view := func(step string, realized float64, count, wins int64, resetAt *time.Time, old ...bool) {
		t.Helper()
		v, err := ConsolePortfolio(ctx, d, t0.Add(time.Hour))
		check(err)
		at := v["resetAt"].(*time.Time)
		if v["realizedTotal"] != realized || v["dayPnl"] != realized || v["tradeCount"] != count || v["winCount"] != wins || (at == nil) != (resetAt == nil) || at != nil && !at.Equal(*resetAt) {
			t.Fatalf("%s: %v, resetAt %v", step, v, at)
		}
		trades := v["trades"].([]map[string]any)
		if len(trades) != len(old) {
			t.Fatalf("%s: %d trades, want %d", step, len(trades), len(old))
		}
		for i, tr := range trades {
			if (tr["beforeReset"] == true) != old[i] {
				t.Fatalf("%s: trade %d: %v", step, i, tr)
			}
		}
	}

	check(Halt(ctx, d, "halt", "test", t0))
	check(ResetHalt(ctx, d, "halt-reset", t0))
	trade("a", 101)
	view("halt reset only", 1, 1, 1, nil, false)

	first, second := t0.Add(time.Minute), t0.Add(2*time.Minute)
	mustOpen(t, d, "forced", OpenInput{Notional: 100, Price: 100, Leverage: 2, Stop: 95})
	check(Mark(ctx, d, "mark", map[string]float64{"WTI": 103}, t0))
	check(ResetBalance(ctx, d, "r1", first))
	view("after the reset", 0, 0, 0, &first, true, true)
	trade("b", 105)
	view("trade after the reset", 5, 1, 1, &first, false, true, true)
	check(ResetBalance(ctx, d, "r2", second))
	trade("c", 98)
	view("newest reset", -2, 1, 0, &second, false, true, true, true)

	d = setup(t, 1000)
	check(ResetBalance(ctx, d, "empty", first))
	view("reset without trades", 0, 0, 0, &first)
	trade("d", 101)
	view("first trade ever", 1, 1, 1, &first, false)
}

func TestResetBalance(t *testing.T) {
	d := setup(t, 1000)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string) {
		t.Helper()
		_, err := d.ExecContext(ctx, q)
		check(err)
	}
	mustOpen(t, d, "long", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Granularity: &m5})
	mustOpen(t, d, "short", OpenInput{Instrument: "ABC", Side: "short", Notional: 1000, Price: 50, Leverage: 10, Stop: 55, Granularity: &m5})
	mustOpen(t, d, "no combo", OpenInput{Notional: 100, Price: 100, Leverage: 10, Stop: 95})
	check(Mark(ctx, d, "mark", map[string]float64{"WTI": 102, "ABC": 48}, bar(1)))
	candles(t, d, [4]float64{3, 104, 105, 103}, [4]float64{2, 90, 91, 89})
	// The drawdown kill switch halts and keeps the positions open.
	exec(`UPDATE ledger_account SET halted = 1, peak_equity = 1200`)

	before := dump(t, d)
	unchanged := func(step string) {
		t.Helper()
		if after := dump(t, d); after != before {
			t.Fatalf("%s changed the ledger:\n%s\n%s", step, before, after)
		}
	}
	exec(`CREATE TRIGGER fail_second_close BEFORE INSERT ON ledger_trades WHEN NEW.instrument = 'ABC' BEGIN SELECT RAISE(ABORT, 'mid'); END`)
	if err := ResetBalance(ctx, d, "r", bar(4)); err == nil {
		t.Fatal("a failed close did not fail the reset")
	}
	unchanged("a failure at the second close")
	exec(`DROP TRIGGER fail_second_close`)
	injected := errors.New("injected")
	beforeCommit = func(string) error { return injected }
	t.Cleanup(func() { beforeCommit = nil })
	if err := ResetBalance(ctx, d, "r", bar(4)); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	unchanged("a failed commit")
	beforeCommit = nil

	check(ResetBalance(ctx, d, "r", bar(4)))
	var trades, account, journal string
	check(d.QueryRowContext(ctx, `SELECT group_concat(position_id||' '||close_price||' '||realized||' '||close_reason, ', ' ORDER BY id) FROM ledger_trades`).Scan(&trades))
	// The long takes the newest bar over its older mark. The others have no stored bar and take the mark.
	if want := "1 104.0 40.0 reset, 2 48.0 40.0 reset, 3 102.0 2.0 reset"; trades != want {
		t.Fatalf("trades %s, want %s", trades, want)
	}
	check(d.QueryRowContext(ctx, `SELECT cash||' '||peak_equity||' '||halted||' '||(SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL) FROM ledger_account`).Scan(&account))
	if account != "1000.0 1000.0 0 0" {
		t.Fatalf("account %s", account)
	}
	check(d.QueryRowContext(ctx, `SELECT group_concat(reason||' '||context) FROM ledger_journal WHERE action = 'reset'`).Scan(&journal))
	if want := `balance {"cash":790,"halted":true,"peakEquity":1200,"throughTradeId":3}`; journal != want {
		t.Fatalf("journal %s, want %s", journal, want)
	}

	mustOpen(t, d, "next", OpenInput{Notional: 100, Price: 100, Leverage: 10, Stop: 95})
	before = dump(t, d)
	check(ResetBalance(ctx, d, "r", bar(5)))
	unchanged("a repeated key")
}

func TestPaperPortfolio(t *testing.T) {
	d := setup(t, 1000)
	check := func(want string) {
		t.Helper()
		before := dump(t, d)
		view, err := PaperPortfolio(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(view)
		var got, expected any
		if err != nil || json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(want), &expected) != nil ||
			!reflect.DeepEqual(got, expected) || dump(t, d) != before {
			t.Fatalf("portfolio %s, want %s, err=%v or ledger changed", raw, want, err)
		}
	}
	check(`{"cash":1000,"equity":1000,"halted":false,"positions":[]}`)
	m5 := "M5"
	in := OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Granularity: &m5}
	mustOpen(t, d, "long", in)
	closed := mustOpen(t, d, "closed", in)
	if err := Close(ctx, d, "exit", closed, 100, "exit", t0); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, d, "short", OpenInput{Instrument: "ABC", Side: "short", Notional: 200, Price: 50, Leverage: 4, Stop: 55, Target: f(40)})
	if err := Mark(ctx, d, "marks", map[string]float64{"WTI": 102, "ABC": 53}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(`{"cash":850,"equity":1008,"halted":false,"positions":[
		{"id":1,"instrument":"WTI","side":"long","notional":1000,"units":10,"entry_price":100,"entry_time":"2026-01-05T10:00:00Z",
		 "leverage":10,"margin":100,"stop":95,"target":null,"last_mark":102,"granularity":"M5","unrealized":20},
		{"id":3,"instrument":"ABC","side":"short","notional":200,"units":4,"entry_price":50,"entry_time":"2026-01-05T10:00:00Z",
		 "leverage":4,"margin":50,"stop":55,"target":40,"last_mark":53,"granularity":null,"unrealized":-12}]}`)
	if _, err := d.Exec("UPDATE ledger_account SET halted=1; UPDATE ledger_positions SET closed_at=entry_time"); err != nil {
		t.Fatal(err)
	}
	check(`{"cash":850,"equity":850,"halted":true,"positions":[]}`)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := PaperPortfolio(canceled, d); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func setup(t *testing.T, balance float64) *sql.DB {
	t.Helper()
	return seed(t, testutil.DB(t), balance)
}

func seed(t *testing.T, pool *sql.DB, balance float64) *sql.DB {
	t.Helper()
	if err := Seed(ctx, pool, balance, t0); err != nil {
		t.Fatal(err)
	}
	return pool
}

func mustOpen(t *testing.T, pool *sql.DB, key string, in OpenInput) int64 {
	t.Helper()
	if in.Instrument == "" {
		in.Instrument = "WTI"
	}
	if in.Side == "" {
		in.Side = "long"
	}
	id, err := Open(ctx, pool, key, in, t0)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// dump renders every row of every ledger table as text, sorted per table, so two dumps compare the whole ledger.
func dump(t *testing.T, pool *sql.DB) string {
	t.Helper()
	var out string
	for _, tbl := range []string{"ledger_account", "ledger_positions", "ledger_trades", "ledger_journal", "ledger_requests"} {
		rows, err := pool.QueryContext(ctx, `SELECT * FROM `+tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					vals[i] = string(b)
				}
			}
			lines = append(lines, fmt.Sprintf("%v", vals))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		sort.Strings(lines)
		out += tbl + "\n" + strings.Join(lines, "\n") + "\n"
	}
	return out
}

func count(t *testing.T, pool *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func cash(t *testing.T, pool *sql.DB) float64 {
	t.Helper()
	var c float64
	if err := pool.QueryRowContext(ctx, `SELECT cash FROM ledger_account`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func TestInjectedErrorLeavesLedgerUnchanged(t *testing.T) {
	injected := errors.New("injected")
	beforeCommit = func(string) error { return injected }
	t.Cleanup(func() { beforeCommit = nil })

	pool := testutil.DB(t)
	before := dump(t, pool)
	if err := Seed(ctx, pool, 10000, t0); !errors.Is(err, injected) || dump(t, pool) != before {
		t.Fatalf("seed: err %v, or the ledger changed", err)
	}

	beforeCommit = nil
	if err := Seed(ctx, pool, 10000, t0); err != nil {
		t.Fatal(err)
	}
	a := mustOpen(t, pool, "a", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95})
	b := mustOpen(t, pool, "b", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95})
	c := mustOpen(t, pool, "c", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Granularity: &m5})
	// A quiet bar and a stop bar, so the replay case reaches the close and the last_judged_at update.
	candles(t, pool, [4]float64{0, 100, 101, 99}, [4]float64{1, 99, 100, 94})
	beforeCommit = func(string) error { return injected }

	for name, op := range map[string]func() error{
		"open": func() error {
			_, err := Open(ctx, pool, "x1", OpenInput{Instrument: "WTI", Side: "short", Notional: 500, Price: 100, Leverage: 10, Stop: 105}, t0)
			return err
		},
		"close":   func() error { return Close(ctx, pool, "x2", a, 101, "manual", t0) },
		"partial": func() error { _, err := ClosePartial(ctx, pool, "x3", b, 4, 101, "manual", t0); return err },
		"fill": func() error {
			_, err := Fill(ctx, pool, "x4", a, Bar{Time: t0, Open: 96, High: 97, Low: 94})
			return err
		},
		"mark":  func() error { return Mark(ctx, pool, "x5", map[string]float64{"WTI": 80}, t0) },
		"halt":  func() error { return Halt(ctx, pool, "x6", "operator", t0) },
		"reset": func() error { return ResetHalt(ctx, pool, "x7", t0) },
		"replay": func() error {
			_, err := Replay(ctx, pool, "x8", c, bar(1))
			return err
		},
	} {
		before := dump(t, pool)
		if err := op(); !errors.Is(err, injected) {
			t.Fatalf("%s: err = %v, want the injected error", name, err)
		}
		if after := dump(t, pool); after != before {
			t.Fatalf("%s changed the ledger:\n%s\n%s", name, before, after)
		}
	}
	// Without the injected error the same replay closes c, so the rolled-back case did reach the writes.
	beforeCommit = nil
	if !replay(t, pool, "x9", c, bar(1)) {
		t.Fatal("replay over the stop bar did not close the position")
	}
}

func TestSameKeyBooksOnce(t *testing.T) { sameKeyBooksOnce(t, setup(t, 10000)) }

func sameKeyBooksOnce(t *testing.T, pool *sql.DB) {
	in := OpenInput{Instrument: "WTI", Side: "long", Notional: 1000, Price: 100, Leverage: 10, Stop: 95}
	a, b := mustOpen(t, pool, "open-a", in), mustOpen(t, pool, "open-a", in)
	if a != b || count(t, pool, `SELECT count(*) FROM ledger_positions`) != 1 {
		t.Fatalf("open replay: ids %d %d", a, b)
	}
	for range 2 {
		if err := Close(ctx, pool, "close-a", a, 101, "manual", t0); err != nil {
			t.Fatal(err)
		}
	}
	c := mustOpen(t, pool, "open-c", in)
	for range 2 {
		if closed, err := Fill(ctx, pool, "fill-c", c, Bar{Time: t0, Open: 96, High: 97, Low: 94}); err != nil || !closed {
			t.Fatalf("fill replay: closed %v err %v", closed, err)
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_trades`); n != 2 {
		t.Fatalf("trades = %d, want 2 (one per key)", n)
	}
	near(t, "cash", cash(t, pool), 10000+(101-100)*10+(95-100)*10)
	if _, err := Open(ctx, pool, "", in, t0); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty key: %v", err)
	}
	if err := Halt(ctx, pool, "open-a", "x", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("key reused for another op: %v", err)
	}
}

func TestSecondCloseRefusedByUniqueKey(t *testing.T) { secondCloseRefused(t, setup(t, 10000)) }

func secondCloseRefused(t *testing.T, pool *sql.DB) {
	id := mustOpen(t, pool, "o", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95})
	if err := Close(ctx, pool, "c1", id, 101, "manual", t0); err != nil {
		t.Fatal(err)
	}
	c := cash(t, pool)
	if err := Close(ctx, pool, "c2", id, 102, "manual", t0); !errors.Is(err, ErrClosed) {
		t.Fatalf("second close: %v, want ErrClosed", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_trades`); n != 1 {
		t.Fatalf("trades = %d, want 1", n)
	}
	near(t, "cash", cash(t, pool), c)
	if _, err := ClosePartial(ctx, pool, "c3", id, 1, 102, "manual", t0); !errors.Is(err, ErrClosed) {
		t.Fatalf("partial close of a closed position: %v, want ErrClosed", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_trades`); n != 1 {
		t.Fatalf("trades after partial = %d, want 1", n)
	}
	near(t, "cash after partial", cash(t, pool), c)
	// A quiet bar on a closed position is refused like a hitting bar, and records no key.
	if _, err := Fill(ctx, pool, "f1", id, Bar{Time: t0, Open: 100, High: 101, Low: 99}); !errors.Is(err, ErrClosed) {
		t.Fatalf("quiet-bar fill of a closed position: %v, want ErrClosed", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_requests WHERE idempotency_key = 'f1'`); n != 0 {
		t.Fatalf("refused fill recorded its key (%d rows)", n)
	}
}

// Open with margin plus commission above cash is refused and leaves the ledger unchanged.
func TestOpenRefusedOnInsufficientCash(t *testing.T) {
	pool := setup(t, 100)
	before := dump(t, pool)
	// Margin 2000/10 = 200 exceeds cash 100.
	_, err := Open(ctx, pool, "o1", OpenInput{Instrument: "WTI", Side: "long", Notional: 2000, Price: 100, Leverage: 10, Stop: 95}, t0)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("open over cash: %v, want ErrInvalid", err)
	}
	near(t, "cash", cash(t, pool), 100)
	if n := count(t, pool, `SELECT count(*) FROM ledger_positions`); n != 0 {
		t.Fatalf("positions = %d, want 0", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_requests WHERE idempotency_key = 'o1'`); n != 0 {
		t.Fatalf("refused open recorded its key (%d rows)", n)
	}
	if after := dump(t, pool); after != before {
		t.Fatalf("refused open changed the ledger:\n%s\n%s", before, after)
	}
}

// A key replayed for another position is refused and books nothing on that position.
func TestKeyBoundToTarget(t *testing.T) {
	pool := setup(t, 10000)
	in := OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Target: f(110)}
	a, b, c, d := mustOpen(t, pool, "oa", in), mustOpen(t, pool, "ob", in), mustOpen(t, pool, "oc", in), mustOpen(t, pool, "od", in)
	open := func(id int64) bool {
		return count(t, pool, fmt.Sprintf(`SELECT count(*) FROM ledger_positions WHERE id = %d AND closed_at IS NULL`, id)) == 1
	}
	if err := Close(ctx, pool, "c1", a, 101, "manual", t0); err != nil {
		t.Fatal(err)
	}
	if err := Close(ctx, pool, "c1", b, 101, "manual", t0); !errors.Is(err, ErrInvalid) || !open(b) {
		t.Fatalf("close key reused on another position: %v, open %v", err, open(b))
	}
	if _, err := ClosePartial(ctx, pool, "p1", b, 1, 101, "manual", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := ClosePartial(ctx, pool, "p1", c, 1, 101, "manual", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("partial key reused on another position: %v", err)
	}
	if closed, err := Fill(ctx, pool, "f1", c, Bar{Time: t0, Open: 100, High: 101, Low: 99}); err != nil || closed {
		t.Fatalf("quiet bar: closed %v err %v", closed, err)
	}
	if _, err := Fill(ctx, pool, "f1", d, Bar{Time: t0, Open: 96, High: 97, Low: 94}); !errors.Is(err, ErrInvalid) || !open(d) {
		t.Fatalf("quiet-bar fill key reused on another position: %v, open %v", err, open(d))
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_trades`); n != 2 {
		t.Fatalf("trades = %d, want 2 (close a, partial of b)", n)
	}
}

// Key "k1" and instrument " WTI " are accepted; the instrument is stored trimmed, so a "WTI" quote marks it.
func TestTrimmedInstrumentIsMarked(t *testing.T) {
	pool := setup(t, 10000)
	id := mustOpen(t, pool, "k1", OpenInput{Instrument: " WTI ", Notional: 1000, Price: 100, Leverage: 10, Stop: 90})
	if err := Mark(ctx, pool, "m1", map[string]float64{"WTI": 102}, t0); err != nil {
		t.Fatal(err)
	}
	var instrument string
	var mark float64
	if err := pool.QueryRowContext(ctx, `SELECT instrument, last_mark FROM ledger_positions WHERE id = $1`, id).Scan(&instrument, &mark); err != nil || instrument != "WTI" || mark != 102 {
		t.Fatalf("instrument %q mark %v err %v", instrument, mark, err)
	}
}

// Input checks run before any database access, so a nil pool proves nothing was written.
func TestInputRefusedBeforeWrite(t *testing.T) {
	valid := OpenInput{Instrument: "WTI", Side: "short", Notional: 1000, Price: 100, Leverage: 10, Stop: 105}
	for _, key := range []string{"", "   "} {
		if _, err := Open(ctx, nil, key, valid, t0); !errors.Is(err, ErrNoKey) {
			t.Fatalf("key %q: %v, want ErrNoKey", key, err)
		}
	}
	for _, instrument := range []string{"", "   "} {
		in := valid
		in.Instrument = instrument
		if _, err := Open(ctx, nil, "k1", in, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("instrument %q: %v, want ErrInvalid", instrument, err)
		}
	}
	for _, spread := range []float64{100, 101} {
		in := valid
		in.Spread = spread
		if _, err := Open(ctx, nil, "k1", in, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("spread %v at price 100: %v, want ErrInvalid", spread, err)
		}
	}
	for name, in := range map[string]OpenInput{
		"long stop above price":    {Side: "long", Stop: 105},
		"long stop at price":       {Side: "long", Stop: 100},
		"long target below price":  {Side: "long", Stop: 95, Target: f(98)},
		"short stop below price":   {Side: "short", Stop: 95},
		"short target above price": {Side: "short", Stop: 105, Target: f(102)},
	} {
		in.Instrument, in.Notional, in.Price, in.Leverage = "WTI", 1000, 100, 10
		if _, err := Open(ctx, nil, "k1", in, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v, want ErrInvalid", name, err)
		}
	}
	// The target sits beyond the price but at or within the entry after spread.
	for name, in := range map[string]OpenInput{
		"long target at entry":  {Side: "long", Stop: 95, Target: f(102), Spread: 2},
		"long target inside":    {Side: "long", Stop: 95, Target: f(101), Spread: 2},
		"short target at entry": {Side: "short", Stop: 105, Target: f(98), Spread: 2},
		"short target inside":   {Side: "short", Stop: 105, Target: f(99), Spread: 2},
	} {
		in.Instrument, in.Notional, in.Price, in.Leverage = "WTI", 1000, 100, 10
		if _, err := Open(ctx, nil, "k1", in, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v, want ErrInvalid", name, err)
		}
	}
	// An empty key fails after validation, so ErrNoKey proves the input passed.
	for name, in := range map[string]OpenInput{
		"long":  {Side: "long", Stop: 95, Target: f(110)},
		"short": {Side: "short", Stop: 105, Target: f(90)},
	} {
		in.Instrument, in.Notional, in.Price, in.Leverage = "WTI", 1000, 100, 10
		if _, err := Open(ctx, nil, "", in, t0); !errors.Is(err, ErrNoKey) {
			t.Fatalf("%s on the correct side: %v, want ErrNoKey", name, err)
		}
	}
	for name, bar := range map[string]Bar{
		"zero":                     {},
		"no time":                  {Open: 96, High: 97, Low: 94},
		"open <= 0":                {Time: t0, Open: 0, High: 97, Low: 94},
		"low > high":               {Time: t0, Open: 96, High: 94, Low: 97},
		"infinite":                 {Time: t0, Open: 96, High: math.Inf(1), Low: 94},
		"NaN low":                  {Time: t0, Open: 96, High: 97, Low: math.NaN()},
		"Open 120 High 100 Low 99": {Time: t0, Open: 120, High: 100, Low: 99},
		"Open 98 High 101 Low 99":  {Time: t0, Open: 98, High: 101, Low: 99},
	} {
		if _, err := Fill(ctx, nil, "k1", 1, bar); !errors.Is(err, ErrInvalid) {
			t.Fatalf("bar %s: %v, want ErrInvalid", name, err)
		}
	}
	for name, bar := range map[string]Bar{
		"Open 100 High 101 Low 99": {Time: t0, Open: 100, High: 101, Low: 99},
		"Open 99 High 101 Low 99":  {Time: t0, Open: 99, High: 101, Low: 99},
		"Open 101 High 101 Low 99": {Time: t0, Open: 101, High: 101, Low: 99},
	} {
		if _, err := Fill(ctx, nil, "", 1, bar); !errors.Is(err, ErrNoKey) {
			t.Fatalf("bar %s: %v, want ErrNoKey", name, err)
		}
	}
	var zero time.Time
	for name, op := range map[string]func() error{
		"seed":  func() error { return Seed(ctx, nil, 10000, zero) },
		"open":  func() error { _, err := Open(ctx, nil, "k1", valid, zero); return err },
		"close": func() error { return Close(ctx, nil, "k1", 1, 101, "manual", zero) },
		"partial": func() error {
			_, err := ClosePartial(ctx, nil, "k1", 1, 1, 101, "manual", zero)
			return err
		},
		"mark":  func() error { return Mark(ctx, nil, "k1", map[string]float64{"WTI": 100}, zero) },
		"halt":  func() error { return Halt(ctx, nil, "k1", "operator", zero) },
		"reset": func() error { return ResetHalt(ctx, nil, "k1", zero) },
		"replay": func() error {
			_, err := Replay(ctx, nil, "k1", 1, zero)
			return err
		},
		"reset balance": func() error { return ResetBalance(ctx, nil, "k1", zero) },
		"resume":        func() error { return ResumePause(ctx, nil, 1, zero) },
	} {
		if err := op(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s with a zero time: %v, want ErrInvalid", name, err)
		}
	}
}

func TestMoney(t *testing.T) {
	pool := setup(t, 10000)
	// Long: entry 100.1 (spread), 10 units, margin 100, commission 1 at open only.
	id := mustOpen(t, pool, "o1", OpenInput{Notional: 1000, Price: 100, Spread: 0.1, Leverage: 10, Commission: 1, Stop: 95})
	near(t, "cash after open", cash(t, pool), 9899)
	if err := Close(ctx, pool, "c1", id, 101, "manual", t0); err != nil {
		t.Fatal(err)
	}
	near(t, "cash after close", cash(t, pool), 9899+100+0.9*10)

	// Short partial: entry 99.9 (a short pays the spread below price), 4 of 10 units close at 95 as a child position.
	start := cash(t, pool)
	id = mustOpen(t, pool, "o2", OpenInput{Side: "short", Notional: 1000, Price: 100, Spread: 0.1, Leverage: 10, Stop: 105})
	var entry float64
	if err := pool.QueryRowContext(ctx, `SELECT entry_price FROM ledger_positions WHERE id = $1`, id).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	near(t, "short entry_price", entry, 99.9)
	child, err := ClosePartial(ctx, pool, "p2", id, 4, 95, "manual", t0)
	if err != nil {
		t.Fatal(err)
	}
	var units, margin, notional float64
	var parent int64
	if err := pool.QueryRowContext(ctx, `SELECT units, margin, notional FROM ledger_positions WHERE id = $1`, id).Scan(&units, &margin, &notional); err != nil {
		t.Fatal(err)
	}
	near(t, "units", units, 6)
	near(t, "margin", margin, 60)
	near(t, "notional", notional, 600)
	if err := pool.QueryRowContext(ctx, `SELECT p.parent_id FROM ledger_trades t JOIN ledger_positions p ON p.id = t.position_id WHERE t.position_id = $1`, child).Scan(&parent); err != nil || parent != id {
		t.Fatalf("child trade: parent %d err %v", parent, err)
	}
	near(t, "cash after partial", cash(t, pool), start-100+40+(99.9-95)*4)
	if _, err := ClosePartial(ctx, pool, "p3", id, 6, 95, "manual", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("partial of all units: %v", err)
	}

	// Fill uses fill.Check: a bar that misses both levels closes nothing; a stop touch fills at the stop.
	id = mustOpen(t, pool, "o3", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Target: f(110)})
	if closed, err := Fill(ctx, pool, "f3a", id, Bar{Time: t0, Open: 100, High: 101, Low: 99}); err != nil || closed {
		t.Fatalf("quiet bar: closed %v err %v", closed, err)
	}
	if closed, err := Fill(ctx, pool, "f3b", id, Bar{Time: t0.Add(time.Hour), Open: 96, High: 97, Low: 94}); err != nil || !closed {
		t.Fatalf("stop bar: closed %v err %v", closed, err)
	}
	var price float64
	var reason string
	if err := pool.QueryRowContext(ctx, `SELECT close_price, close_reason FROM ledger_trades WHERE position_id = $1`, id).Scan(&price, &reason); err != nil || price != 95 || reason != "stop" {
		t.Fatalf("fill trade: %v %q %v", price, reason, err)
	}
}

func TestDrawdownUsesPortfolioEquityAtExactLimit(t *testing.T) {
	d := setup(t, 1000)
	mark := func(i int, price, limit float64) bool {
		t.Helper()
		bar := t0.Add(time.Duration(i) * 5 * time.Minute)
		halted, err := MarkCombo(ctx, d, fmt.Sprintf("mark%d", i), "WTI", "M5", price, limit, 0, bar, bar.Add(5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return halted
	}
	mark(0, 100, 3)
	g := "M5"
	in := OpenInput{Price: 100, Notional: 100, Leverage: 7, Stop: 90, Granularity: &g}
	mustOpen(t, d, "first", in)
	in.Notional = 500
	mustOpen(t, d, "second", in)
	if mark(1, 95, 3) {
		t.Error("exactly 3% drawdown halted the account")
	}
	if !mark(2, 95, math.Nextafter(3, 0)) {
		t.Fatal("strict breach failed to halt")
	}
	if err := ResetHalt(ctx, d, "reset", t0.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	view, err := PaperPortfolio(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	var peak float64
	if err := d.QueryRow("SELECT peak_equity FROM ledger_account").Scan(&peak); err != nil {
		t.Fatal(err)
	}
	if peak != 970 || peak != view["equity"] {
		t.Fatalf("reset peak %v, portfolio equity %v, want 970", peak, view["equity"])
	}
}

func TestLiquidationAfterDrawdownHalt(t *testing.T) {
	for _, price := range []float64{80, 79} {
		t.Run(fmt.Sprintf("price%g", price), func(t *testing.T) {
			d := setup(t, 1000)
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil); err != nil {
				t.Fatal(err)
			}
			g := "M5"
			mustOpen(t, d, "first", OpenInput{Notional: 5000, Price: 100, Leverage: 10, Stop: 50, Granularity: &g})
			mustOpen(t, d, "second", OpenInput{Instrument: "ABC", Notional: 100, Price: 100, Leverage: 10, Stop: 50})
			mark := func(i int, quote float64, wantHalted bool) {
				t.Helper()
				bar := t0.Add(time.Duration(i) * 5 * time.Minute)
				halted, err := MarkCombo(ctx, d, fmt.Sprintf("mark%d", i), "WTI", g, quote, 20, 0, bar, bar.Add(5*time.Minute))
				if err != nil || halted != wantHalted {
					t.Fatalf("mark %d: halted=%v, err=%v", i, halted, err)
				}
			}
			mark(0, 100, false)
			mark(1, 95, true)
			mark(2, 95, true)
			if count(t, d, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 2 {
				t.Fatal("drawdown closed positions at positive equity")
			}
			mark(3, price, true)
			if count(t, d, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 0 {
				t.Fatal("positions remain open at nonpositive equity")
			}
			mark(3, price, true)
			mark(4, price, true)
			near(t, "cash", cash(t, d), 1000+50*(price-100))
			if count(t, d, "SELECT count(*) FROM ledger_trades WHERE close_reason='margin'") != 1 ||
				count(t, d, "SELECT count(*) FROM ledger_trades WHERE close_reason='halt'") != 1 ||
				count(t, d, "SELECT count(*) FROM ledger_journal WHERE action='halt'") != 2 ||
				count(t, d, "SELECT count(*) FROM alert_deliveries") != 2 {
				t.Fatal("expected one margin close, one liquidation, one drawdown notice and one liquidation notice")
			}
			wantLiquidationNotice(t, d, 3, 1000+50*(price-100))
		})
	}
}

// wantLiquidationNotice requires exactly one halt message for bar i of WTI|M5 that reports equity and links the Portfolio.
func wantLiquidationNotice(t *testing.T, d *sql.DB, i int, equity float64) {
	t.Helper()
	var message, link string
	id := "WTI|M5|" + t0.Add(time.Duration(i)*5*time.Minute).Format(time.RFC3339) + "|halt"
	if err := d.QueryRow("SELECT event->>'message', event->>'deepLink' FROM alert_deliveries WHERE alert_id=?", id).Scan(&message, &link); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("bot halted — equity %.2f, all positions closed", equity); message != want || !strings.HasSuffix(link, "/portfolio") {
		t.Fatalf("message %q link %q, want %q and the Portfolio", message, link, want)
	}
}

// One gap takes the equity below 0 without an earlier drawdown stop. The bot also loses more than its own limit.
func TestLiquidationQueuesOneHaltAndKeepsThePause(t *testing.T) {
	d := setup(t, 1000)
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil); err != nil {
		t.Fatal(err)
	}
	g := "M5"
	mustOpen(t, d, "first", OpenInput{Notional: 5000, Price: 100, Leverage: 10, Stop: 50, Granularity: &g})
	for _, i := range []int{1, 1, 2} {
		bar := t0.Add(time.Duration(i) * 5 * time.Minute)
		if halted, err := MarkCombo(ctx, d, fmt.Sprintf("mark%d", i), "WTI", g, 79, 20, 3, bar, bar.Add(5*time.Minute)); err != nil || !halted {
			t.Fatalf("mark %d: halted=%v, err=%v", i, halted, err)
		}
	}
	wantLiquidationNotice(t, d, 1, -50)
	if count(t, d, "SELECT count(*) FROM alert_deliveries WHERE event->>'kind'='halt'") != 1 ||
		count(t, d, "SELECT count(*) FROM alert_deliveries WHERE event->>'kind'='pause'") != 1 {
		t.Fatal("want one halt message and one pause message")
	}
}

func TestMarginCloseHaltAndReset(t *testing.T) {
	pool := setup(t, 10000)
	// 900 units, margin 9000, cash 1000. At 88 the loss 10800 exceeds the margin and leaves equity < 0.
	mustOpen(t, pool, "o1", OpenInput{Notional: 90000, Price: 100, Leverage: 10, Stop: 50})
	if err := Mark(ctx, pool, "m1", map[string]float64{"WTI": 88, "XAU": 0}, t0); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_trades WHERE close_reason = 'margin'`); n != 1 {
		t.Fatalf("margin closes = %d", n)
	}
	near(t, "cash", cash(t, pool), 1000+9000-10800)
	if n := count(t, pool, `SELECT count(*) FROM ledger_account WHERE halted`); n != 1 {
		t.Fatal("equity <= 0 did not halt")
	}
	if _, err := Open(ctx, pool, "o2", OpenInput{Instrument: "WTI", Side: "long", Notional: 1, Price: 100, Leverage: 10, Stop: 50}, t0); !errors.Is(err, ErrHalted) {
		t.Fatalf("open while halted: %v", err)
	}
	if err := ResetHalt(ctx, pool, "r1", t0); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM ledger_account WHERE halted`); n != 0 {
		t.Fatal("reset did not clear the halt")
	}
}

func TestHaltClosesAtLastMark(t *testing.T) {
	pool := setup(t, 10000)
	id := mustOpen(t, pool, "o1", OpenInput{Notional: 1000, Price: 100, Leverage: 10, Stop: 90})
	if err := Mark(ctx, pool, "m1", map[string]float64{"WTI": 102}, t0); err != nil {
		t.Fatal(err)
	}
	if err := Halt(ctx, pool, "h1", "operator", t0); err != nil {
		t.Fatal(err)
	}
	var price float64
	if err := pool.QueryRowContext(ctx, `SELECT close_price FROM ledger_trades WHERE position_id = $1 AND close_reason = 'halt'`, id).Scan(&price); err != nil || price != 102 {
		t.Fatalf("halt close: %v %v", price, err)
	}
	near(t, "cash", cash(t, pool), 10000+20)
}

// The wanted values follow openPosition in scripts/portfolio.mjs at price 70, spread 0.06 and leverage 10:
// equity = cash + locked margin + unrealized at the last mark (10000 without a mark),
// maxMargin = min(riskPct% of equity, allocationPct% of equity - locked), notional sized down to
// maxMargin * leverage, margin = notional / leverage, entry = price + spread, cash = 10000 - locked - margin.
func TestCappedOpenFollowsNodeSizing(t *testing.T) {
	for _, c := range []struct {
		name                               string
		locked, mark, risk, alloc, request float64
		notional, cash                     float64
		refusal                            string
	}{
		{name: "within budget", risk: 1, alloc: 50, request: 500, notional: 500, cash: 9950},
		{name: "risk cap", risk: 1, alloc: 50, request: 5000, notional: 1000, cash: 9900},
		{name: "allocation cap", locked: 400, risk: 2, alloc: 5, request: 5000, notional: 1000, cash: 9500},
		{name: "exhausted budget", locked: 400, risk: 2, alloc: 4, request: 5000, cash: 9600, refusal: "no budget (allocation cap exhausted)"},
		// Marked at 71.23: unrealized 4000/70*1.23 = 70.2857..., equity 10070.2857..., risk cap 1% = 100.702857... margin.
		{name: "risk cap over unrealized", locked: 400, mark: 71.23, risk: 1, alloc: 50, request: 5000, notional: 1007.0285714285714, cash: 9499.297142857143},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := setup(t, 10000)
			if c.locked > 0 { // spread 0 keeps the equity at 10000 until a mark
				mustOpen(t, d, "locked", OpenInput{Instrument: "WTICO/USD", Notional: c.locked * 10, Price: 70, Leverage: 10, Stop: 60})
			}
			if c.mark > 0 {
				if err := Mark(ctx, d, "mark", map[string]float64{"WTICO/USD": c.mark}, t0); err != nil {
					t.Fatal(err)
				}
			}
			in := OpenInput{Instrument: "WTICO/USD", Side: "long", Notional: c.request, Price: 70, Spread: 0.06, Leverage: 10,
				Stop: 60, RiskPct: c.risk, AllocationPct: c.alloc, MaxPositions: 3}
			id, err := Open(ctx, d, "sized", in, t0)
			near(t, "cash", cash(t, d), c.cash)
			if c.refusal != "" {
				if !errors.Is(err, ErrRefused) || count(t, d, `SELECT count(*) FROM ledger_journal WHERE action='skip' AND idempotency_key='sized' AND reason='`+c.refusal+`'`) != 1 {
					t.Fatalf("want refusal %q, got %v", c.refusal, err)
				}
				return
			}
			var notional, margin, entry float64
			if err != nil || d.QueryRowContext(ctx, `SELECT notional, margin, entry_price FROM ledger_positions WHERE id=?`, id).Scan(&notional, &margin, &entry) != nil {
				t.Fatal(err)
			}
			near(t, "notional", notional, c.notional)
			near(t, "margin", margin, c.notional/10)
			near(t, "entry", entry, 70.06)
		})
	}
}

func TestThePositionsOfOandaAndAlpacaDoNotBlockEachOther(t *testing.T) {
	for _, c := range [][2]string{{"ALP/T", "WTI"}, {"WTI", "ALP/T"}} {
		d := setup(t, 10000)
		open := func(instrument string) error {
			_, err := Open(ctx, d, instrument, OpenInput{Instrument: instrument, Side: "long", Notional: 100, Price: 100, Leverage: 1, Stop: 95, MaxPositions: 3}, t0)
			return err
		}
		for i := range 3 {
			if err := open(fmt.Sprint(c[0], i)); err != nil {
				t.Fatal(err)
			}
		}
		if err := open(c[0] + "3"); !errors.Is(err, ErrRefused) || count(t, d, `SELECT count(*) FROM ledger_journal WHERE action='skip' AND reason='max 3 concurrent positions'`) != 1 {
			t.Errorf("position 4 of %s: %v", c[0], err)
		}
		if err := open(c[1]); err != nil {
			t.Errorf("%s beside three positions of %s: %v", c[1], c[0], err)
		}
	}
}

// The risk caps are those of queue.ResolvePaperTerms for a stock with the default values, with riskPct 2 and the leverages 1
// and 5, and with riskPct 5 and 3 positions. An instrument of oanda has riskPct 1 and the leverage 10.
func TestTheLargestTradeFollowsTheRiskCapAndTheLeverage(t *testing.T) {
	for _, c := range []struct {
		instrument               string
		risk, leverage, notional float64
	}{{"ALP/T", 10, 1, 1000}, {"ALP/T", 20, 1, 2000}, {"ALP/T", 4, 5, 2000}, {"ALP/T", 100.0 / 3, 1, 10000.0 / 3}, {"WTI", 1, 10, 1000}} {
		d := setup(t, 10000)
		mustOpen(t, d, "sized", OpenInput{Instrument: c.instrument, Notional: 50000, Price: 100, Leverage: c.leverage, Stop: 95, RiskPct: c.risk, MaxPositions: 3})
		var notional, margin float64
		if err := d.QueryRowContext(ctx, `SELECT notional, margin FROM ledger_positions`).Scan(&notional, &margin); err != nil {
			t.Fatal(err)
		}
		near(t, c.instrument+" notional", notional, c.notional)
		near(t, c.instrument+" margin", margin, c.notional/c.leverage)
	}
}

func TestCappedOpenRefusalsJournalOnce(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		in           OpenInput
	}{
		{"max positions", "max 1 concurrent positions", OpenInput{MaxPositions: 1}},
		{"insufficient cash", "insufficient cash for margin + commission", OpenInput{Commission: 10000, MaxPositions: 3}},
		{"risk cap exhausted", "no budget (risk cap exhausted)", OpenInput{RiskPct: 1e-12}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := setup(t, 10000)
			mustOpen(t, d, "first", OpenInput{Notional: 100, Price: 100, Leverage: 10, Stop: 95})
			in := c.in
			in.Instrument, in.Side, in.Notional, in.Price, in.Leverage, in.Stop = "WTI", "long", 100, 100, 10, 95
			for range 2 {
				if _, err := Open(ctx, d, "refused", in, t0); !errors.Is(err, ErrRefused) {
					t.Fatalf("want ErrRefused, got %v", err)
				}
				if count(t, d, `SELECT count(*) FROM ledger_journal WHERE action='skip' AND reason='`+c.reason+`'`) != 1 ||
					count(t, d, `SELECT count(*) FROM ledger_journal`) != 3 || count(t, d, `SELECT count(*) FROM ledger_positions`) != 1 {
					t.Fatal("a refusal booked a position or journaled more than once")
				}
			}
			near(t, "cash", cash(t, d), 9990)
		})
	}
	d := setup(t, 10)
	before := dump(t, d)
	in := OpenInput{Instrument: "WTI", Side: "long", Notional: 1000, Price: 100, Leverage: 10, Stop: 95}
	if _, err := Open(ctx, d, "uncapped", in, t0); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrRefused) || dump(t, d) != before {
		t.Fatalf("an uncapped open without cash must fail and write nothing: %v", err)
	}
	in.RiskPct = -1
	if _, err := Open(ctx, d, "negative", in, t0); !errors.Is(err, ErrInvalid) || dump(t, d) != before {
		t.Fatalf("negative cap: %v", err)
	}
	in.RiskPct, in.Stop = 0, 101
	if err := in.Validate(t0); !errors.Is(err, ErrSide) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("misplaced stop: %v", err)
	}
	if err := Skip(ctx, d, "blank", " ", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("skip without reason: %v", err)
	}
}

func TestCappedOpenParallelKeepsMaxPositions(t *testing.T) {
	d := setup(t, 10000)
	mustOpen(t, d, "first", OpenInput{Notional: 100, Price: 100, Leverage: 10, Stop: 95})
	in := OpenInput{Instrument: "WTI", Side: "long", Notional: 100, Price: 100, Leverage: 10, Stop: 95, MaxPositions: 2}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = Open(ctx, d, fmt.Sprintf("granularity%d", i), in, t0) })
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, ErrRefused) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 || count(t, d, `SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL`) != 2 {
		t.Fatalf("parallel opens passed max positions: %d refused", refused)
	}
}

func TestCappedOpenParallelSharesCash(t *testing.T) {
	d := setup(t, 1000)
	// Each open needs 300 margin, so the cash fits three. MaxPositions equals the number of opens, so only the cash refuses.
	in := OpenInput{Instrument: "WTI", Side: "long", Notional: 3000, Price: 100, Leverage: 10, Stop: 95, MaxPositions: 8}
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = Open(ctx, d, fmt.Sprintf("bot%d", i), in, t0) })
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, ErrRefused) {
			refused++
		} else if err != nil {
			t.Errorf("open failed without a recorded refusal: %v", err)
		}
	}
	booked := count(t, d, `SELECT count(*) FROM ledger_positions`)
	skips := count(t, d, `SELECT count(*) FROM ledger_journal WHERE action = 'skip' AND reason LIKE 'insufficient cash%'`)
	if booked != 3 || refused != 5 || skips != 5 {
		t.Errorf("booked %d, refused %d, cash skips %d; want 3, 5, 5", booked, refused, skips)
	}
	near(t, "cash", cash(t, d), 100)
}
