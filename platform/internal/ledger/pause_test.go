package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// pauseRig marks one WTI bot per bar on a 10000 book. With the defaults its limit is 666.67.
type pauseRig struct {
	t    *testing.T
	d    *sql.DB
	pct  float64
	max  int
	bars int
}

func newPauseRig(t *testing.T) *pauseRig {
	return &pauseRig{t: t, d: setup(t, 10000), pct: 20, max: 3}
}

func (r *pauseRig) check(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// book closes one trade of 100 units with this result. A nil granularity is a trade without a timeframe.
func (r *pauseRig) book(granularity *string, realized float64) {
	r.t.Helper()
	key := fmt.Sprint("trade", count(r.t, r.d, "SELECT count(*) FROM ledger_positions"))
	id := mustOpen(r.t, r.d, key, OpenInput{Notional: 10000, Price: 100, Leverage: 20, Stop: 1, Granularity: granularity})
	r.check(Close(ctx, r.d, key+":close", id, 100+realized/100, "exit", t0))
}

func (r *pauseRig) tryMark(i int, granularity string) error {
	_, err := MarkCombo(ctx, r.d, fmt.Sprintf("mark:%s:%d", granularity, i), "WTI", granularity, 100, r.pct, r.max, bar(i), bar(i+1))
	return err
}

// mark settles the next M5 bar and returns the active pause of the bot.
func (r *pauseRig) mark() *Pause {
	r.t.Helper()
	r.bars++
	r.check(r.tryMark(r.bars, m5))
	return r.active(m5)
}

func (r *pauseRig) active(granularity string) *Pause {
	r.t.Helper()
	p, err := Pauses(ctx, r.d)
	r.check(err)
	return p["WTI|"+granularity]
}

func (r *pauseRig) expect(step string, paused bool) *Pause {
	r.t.Helper()
	p := r.mark()
	if (p != nil) != paused {
		r.t.Fatalf("%s: pause %+v, want paused %t", step, p, paused)
	}
	return p
}

func (r *pauseRig) rows(action string) int {
	r.t.Helper()
	return count(r.t, r.d, "SELECT count(*) FROM ledger_journal WHERE action='"+action+"'")
}

func (r *pauseRig) pushover() {
	r.t.Helper()
	_, _, err := settings.Write(ctx, r.d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil)
	r.check(err)
}

func TestPauseLimit(t *testing.T) {
	for _, c := range []struct {
		name   string
		pct    float64
		max    int
		trades []float64
		paused bool
	}{
		{"defaults below", 20, 3, []float64{-600}, false},
		{"defaults above", 20, 3, []float64{-700}, true},
		{"unset drawdown uses the default", 0, 3, []float64{-700}, true},
		{"at the limit", 21, 3, []float64{-700}, false},
		{"just above the limit", 21, 3, []float64{-701}, true},
		{"own drawdown below", 6, 3, []float64{-150}, false},
		{"own drawdown above", 6, 3, []float64{-250}, true},
		{"one position below", 20, 1, []float64{-1900}, false},
		{"one position above", 20, 1, []float64{-2100}, true},
		{"no position cap", 20, 0, []float64{-3000}, false},
		{"several losses", 20, 3, []float64{-300, -400}, true},
		{"loss after a profit below", 20, 3, []float64{500, -600}, false},
		{"loss after a profit above", 20, 3, []float64{500, -700}, true},
		{"recovered loss", 20, 3, []float64{-600, 500, -200}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.pct, r.max = c.pct, c.max
			for _, realized := range c.trades {
				r.book(&m5, realized)
			}
			r.expect(c.name, c.paused)
		})
	}
}

// Trades of another timeframe and trades without one count for their own bot or for none. A resume ends only the pause
// of its own bot.
func TestPauseCountsOnlyTheBot(t *testing.T) {
	r, m1 := newPauseRig(t), "M1"
	r.book(nil, -900)
	r.book(&m1, -700)
	r.expect("trades of others", false)
	r.check(r.tryMark(1, m1))
	other := r.active(m1)
	if other == nil {
		t.Fatal("the M1 bot is not paused")
	}
	r.expect("beside a paused timeframe", false)
	r.book(nil, 1000) // keeps the account above the drawdown halt
	r.book(&m5, -700)
	r.check(ResumePause(ctx, r.d, r.expect("own loss", true).ID, bar(50)))
	r.expect("own resume", false)
	if p := r.active(m1); p == nil || p.ID != other.ID {
		t.Fatalf("the resume of M5 changed the pause of M1: %+v, was %+v", p, other)
	}
}

func TestPauseIsWrittenOnceAndStays(t *testing.T) {
	r := newPauseRig(t)
	r.pushover()
	r.book(&m5, -690)
	p := r.expect("breach", true)
	const reason = "closed trades lost 690.00, limit 666.67"
	if p.Reason != reason || !p.At.Equal(bar(2)) || p.StartingBalance != 10000 {
		t.Fatalf("pause %+v", p)
	}
	near(t, "loss", p.Loss, 690)
	near(t, "limit", p.Limit, 2000.0/3)
	var id, message string
	r.check(r.d.QueryRow("SELECT alert_id, event->>'message' FROM alert_deliveries").Scan(&id, &message))
	if id != "WTI|M5|"+bar(1).Format("2006-01-02T15:04:05Z")+"|pause" ||
		message != "WTI M5 paused: "+reason+". Open positions keep their stop and target." {
		t.Fatalf("message %s %q", id, message)
	}
	before := dump(t, r.d)
	r.check(r.tryMark(1, m5))
	if dump(t, r.d) != before {
		t.Fatal("a repeated bar changed the ledger")
	}
	for _, step := range []struct {
		name string
		do   func()
	}{
		{"later loss", func() { r.book(&m5, -100) }},
		{"later profit", func() { r.book(&m5, 2000) }},
		{"changed settings", func() { r.pct, r.max = 90, 1 }},
		{"halt reset", func() {
			r.check(Halt(ctx, r.d, "halt", "test", t0))
			r.check(ResetHalt(ctx, r.d, "halt-reset", t0))
		}},
	} {
		step.do()
		if got := r.expect(step.name, true); *got != *p {
			t.Fatalf("%s: pause %+v, was %+v", step.name, got, p)
		}
	}
	if r.rows("pause") != 1 || count(t, r.d, "SELECT count(*) FROM alert_deliveries") != 1 {
		t.Fatal("want one pause row and one message")
	}
}

func TestPauseWithoutPushover(t *testing.T) {
	r := newPauseRig(t)
	r.book(&m5, -700)
	r.expect("breach", true)
	if r.rows("pause") != 1 || count(t, r.d, "SELECT count(*) FROM alert_deliveries") != 0 {
		t.Fatal("want one pause row and no message")
	}
}

// A console address that is missing or cannot be read must not roll back the pause or the drawdown stop.
func TestPauseAndStopLinkToTheConsole(t *testing.T) {
	const fallback = "http://127.0.0.1:3737"
	store := func(value string) func(*pauseRig) {
		return func(r *pauseRig) {
			// one connection, because the switch that lets a value without valid JSON pass holds for its connection only
			c, err := r.d.Conn(ctx)
			r.check(err)
			defer c.Close()
			_, err = c.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON")
			r.check(err)
			_, err = c.ExecContext(ctx, "INSERT INTO settings (key, value, revision) SELECT 'consoleUrl', ?, max(revision) FROM settings_revisions", value)
			r.check(err)
			_, err = c.ExecContext(ctx, "PRAGMA ignore_check_constraints=OFF")
			r.check(err)
		}
	}
	for _, c := range []struct {
		name    string
		prepare func(*pauseRig)
		base    string
	}{
		{"set", store(`"https://desk.example/"`), "https://desk.example"},
		{"missing", func(*pauseRig) {}, fallback},
		{"muted pair", func(r *pauseRig) { // a mute stops only the flip and impulse messages
			_, _, err := settings.Write(ctx, r.d, settings.FromAPI, map[string]any{"mutedPairs": "WTI|M5"}, nil)
			r.check(err)
		}, fallback},
		{"blank", store(`" "`), fallback},
		{"null", store(`null`), fallback},
		{"number", store(`5`), fallback},
		{"object", store(`{"url":"https://desk.example"}`), fallback},
		{"not JSON", store(`https://desk.example`), fallback},
		{"failing read", func(r *pauseRig) {
			_, err := r.d.Exec(`ALTER TABLE settings RENAME TO stored_settings;
				CREATE VIEW settings AS SELECT key, CASE key WHEN 'consoleUrl' THEN json('{') ELSE value END AS value FROM
				(SELECT key, value FROM stored_settings UNION ALL SELECT 'consoleUrl', '')`)
			r.check(err)
			var value string
			err = r.d.QueryRow("SELECT value FROM settings WHERE key='consoleUrl'").Scan(&value)
			if err == nil || errors.Is(err, sql.ErrNoRows) {
				r.t.Fatalf("the read of consoleUrl does not fail: %q, %v", value, err)
			}
		}, fallback},
	} {
		queued := func(r *pauseRig, kind, path string) {
			r.t.Helper()
			var got, link string
			r.check(r.d.QueryRow("SELECT event->>'kind', event->>'deepLink' FROM alert_deliveries").Scan(&got, &link))
			if got != kind || link != c.base+path || count(r.t, r.d, "SELECT count(*) FROM alert_deliveries") != 1 {
				r.t.Fatalf("queued %s with the link %s, want one %s with %s", got, link, kind, c.base+path)
			}
		}
		t.Run("pause/"+c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.pushover()
			c.prepare(r)
			r.book(&m5, -700)
			r.expect("breach", true)
			queued(r, "pause", "/settings#bots")
		})
		t.Run("stop/"+c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.pushover()
			c.prepare(r)
			mustOpen(t, r.d, "big", OpenInput{Notional: 60000, Price: 100, Leverage: 20, Stop: 1, Granularity: &m5})
			r.expect("before the drop", false)
			halted, err := MarkCombo(ctx, r.d, "drop", "WTI", m5, 96, 20, 3, bar(2), bar(3))
			if err != nil || !halted || count(t, r.d, "SELECT halted FROM ledger_account") != 1 {
				t.Fatalf("halted %t, error %v", halted, err)
			}
			queued(r, "halt", "/portfolio")
		})
	}
}

// Equity at or below 0 closes the position and halts the account. The same bar also pauses the bot.
func TestPauseAtTheEquityHalt(t *testing.T) {
	r := newPauseRig(t)
	mustOpen(t, r.d, "big", OpenInput{Notional: 100000, Price: 100, Leverage: 20, Stop: 1, Granularity: &m5})
	if _, err := MarkCombo(ctx, r.d, "crash", "WTI", m5, 50, 20, 3, bar(1), bar(2)); err != nil {
		t.Fatal(err)
	}
	if count(t, r.d, "SELECT halted FROM ledger_account") != 1 || r.active(m5) == nil {
		t.Fatal("want a halted account and a paused bot")
	}
}

func TestPauseRollsBackWithItsMessage(t *testing.T) {
	r := newPauseRig(t)
	r.pushover()
	r.book(&m5, -700)
	mustOpen(t, r.d, "open", OpenInput{Notional: 100, Price: 90, Leverage: 10, Stop: 1, Granularity: &m5})
	before := dump(t, r.d)
	_, err := r.d.Exec("CREATE TRIGGER fail BEFORE INSERT ON alert_deliveries BEGIN SELECT RAISE(ABORT,'queue failed'); END")
	r.check(err)
	if err := r.tryMark(1, m5); err == nil || !strings.Contains(err.Error(), "queue failed") {
		t.Fatalf("mark: %v", err)
	}
	if dump(t, r.d) != before {
		t.Fatal("a failed message left a pause or a mark")
	}
	_, err = r.d.Exec("DROP TRIGGER fail")
	r.check(err)
	r.expect("retry", true)

	var path string
	r.check(r.d.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	r.check(r.d.Close())
	r.d, err = db.Open(ctx, path)
	r.check(err)
	t.Cleanup(func() { r.d.Close() })
	r.check(r.tryMark(1, m5))
	if r.active(m5) == nil || r.rows("pause") != 1 || count(t, r.d, "SELECT count(*) FROM alert_deliveries") != 1 {
		t.Fatal("the restart lost or repeated the pause")
	}
}

func TestResumePause(t *testing.T) {
	r := newPauseRig(t)
	resume := func(id int64, want error) {
		t.Helper()
		before := dump(t, r.d)
		if err := ResumePause(ctx, r.d, id, bar(50)); !errors.Is(err, want) {
			t.Fatalf("resume %d: %v, want %v", id, err, want)
		}
		if want != nil && dump(t, r.d) != before {
			t.Fatalf("a refused resume of %d changed the ledger", id)
		}
	}
	r.book(&m5, -700)
	first := r.expect("first", true).ID
	resume(first+1000, ErrNoPause)
	resume(1, ErrNoPause) // the init row
	resume(first, nil)
	var row string
	r.check(r.d.QueryRow("SELECT reason||' '||at||' '||context FROM ledger_journal WHERE action='resume'").Scan(&row))
	if want := "operator " + db.TS(bar(50)) + ` {"granularity":"M5","instrument":"WTI","throughTradeId":1}`; row != want {
		t.Fatalf("resume row %s, want %s", row, want)
	}
	before := dump(t, r.d)
	resume(first, nil)
	if dump(t, r.d) != before {
		t.Fatal("a repeated resume changed the ledger")
	}
	r.expect("old trades after the resume", false)
	r.book(&m5, -600)
	r.expect("new loss below the limit", false)
	r.book(&m5, -100)
	second := r.expect("new loss above the limit", true).ID
	resume(first, ErrPauseEnded) // its key is stored, and a newer pause is active
	r.check(ResetBalance(ctx, r.d, "reset", bar(51)))
	r.expect("balance reset", false)
	resume(second, ErrPauseEnded)
	resume(first, nil)
	r.book(&m5, -600)
	r.expect("loss after the reset", false)
	r.book(&m5, -100)
	r.expect("breach after the reset", true)
	resume(second, ErrPauseEnded)
	if r.rows("resume") != 1 || r.rows("pause") != 3 {
		t.Fatalf("%d resume rows and %d pause rows", r.rows("resume"), r.rows("pause"))
	}
}

// A ledger from before the limit has trades and no pause row.
func TestPauseOnAnExistingLedger(t *testing.T) {
	r := newPauseRig(t)
	r.book(&m5, -900)
	r.check(ResetBalance(ctx, r.d, "reset", t0))
	r.book(&m5, -600)
	r.expect("only the trades since the reset", false)

	r = newPauseRig(t)
	r.book(&m5, -100)
	r.check(ResetBalance(ctx, r.d, "reset", t0))
	r.book(&m5, -700)
	near(t, "loss", r.expect("already over the limit", true).Loss, 700)
}

func TestDamagedResumeFailsTheMark(t *testing.T) {
	r := newPauseRig(t)
	_, err := r.d.Exec(`INSERT INTO ledger_journal (at, action, reason, context) VALUES (?, 'resume', 'operator', '{"instrument":"WTI","granularity":"M5"}')`, db.TS(t0))
	r.check(err)
	before := dump(t, r.d)
	if err := r.tryMark(1, m5); err == nil || dump(t, r.d) != before {
		t.Fatalf("mark with a damaged resume: %v", err)
	}
	r.check(r.tryMark(1, "M1"))
}
