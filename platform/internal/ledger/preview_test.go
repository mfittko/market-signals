package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func mustPreview(t *testing.T, d *sql.DB, in OpenInput) TradePreview {
	t.Helper()
	p, err := Preview(ctx, d, in, t0)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// plan is a plan on WTI at 100 with the leverage 10 and 1% for one trade: at a balance of 10000, the size is 1000 and 100 is locked.
func plan(side string, stop float64) OpenInput {
	return OpenInput{Instrument: "WTI", Side: side, Price: 100, Leverage: 10, Stop: stop, RiskPct: 1, MaxPositions: 3}
}

func TestPreviewEqualsTheBooking(t *testing.T) {
	at := func(instrument string, notional float64) OpenInput {
		return OpenInput{Instrument: instrument, Notional: notional, Price: 100, Leverage: 10, Stop: 50}
	}
	with := func(in OpenInput, change func(*OpenInput)) OpenInput { change(&in); return in }
	alloc := func(pct float64) OpenInput {
		return with(plan("long", 95), func(in *OpenInput) { in.AllocationPct = pct })
	}
	stock := with(plan("long", 95), func(in *OpenInput) { in.Instrument, in.MaxPositions = "ALP/T", 1 })
	one := with(plan("long", 95), func(in *OpenInput) { in.MaxPositions = 1 })
	for name, c := range map[string]struct {
		before         []OpenInput // booked first
		mark           float64     // of WTI, 0 for none
		halt           bool
		in             OpenInput
		limit, refusal string
		reason         string // of the booking
		locked         float64
		positions      int
	}{
		"long":                  {in: plan("long", 95), limit: "trade"},
		"short":                 {in: plan("short", 105), limit: "trade"},
		"spread and commission": {in: with(plan("short", 105), func(in *OpenInput) { in.Spread, in.Commission = 0.3, 2 }), limit: "trade"},
		"instrument limit":      {in: alloc(0.4), limit: "instrument"},
		"equal limits":          {in: alloc(1), limit: "trade"},
		"money locked":          {before: []OpenInput{at("WTI", 400), at("BCO", 900)}, in: alloc(1), limit: "instrument", locked: 40, positions: 2},
		"an open gain":          {before: []OpenInput{at("WTI", 400)}, mark: 110, in: plan("long", 95), limit: "trade", locked: 40, positions: 1},
		"an open loss":          {before: []OpenInput{at("WTI", 400)}, mark: 93, in: plan("long", 95), limit: "trade", locked: 40, positions: 1},
		"other group is full":   {before: []OpenInput{at("WTI", 400)}, in: stock, limit: "trade"},
		"cash just enough":      {before: []OpenInput{at("BCO", 99000)}, in: plan("long", 95), limit: "trade", positions: 1},
		"group is full": {before: []OpenInput{at("BCO", 400)}, in: one, refusal: "positions",
			reason: "max 1 concurrent positions", positions: 1},
		"stock group is full": {before: []OpenInput{at("ALP/U", 400)}, in: stock, refusal: "positions",
			reason: "max 1 concurrent positions", positions: 1},
		"instrument limit used up": {before: []OpenInput{at("WTI", 400)}, in: alloc(0.4), refusal: "instrument",
			reason: "no budget (allocation cap exhausted)", locked: 40, positions: 1},
		"trade limit used up": {in: with(plan("long", 95), func(in *OpenInput) { in.RiskPct = 1e-12 }), refusal: "trade",
			reason: "no budget (risk cap exhausted)"},
		"cash for the locked money": {before: []OpenInput{at("BCO", 99500)}, in: plan("long", 95), limit: "trade", refusal: "cash",
			reason: "insufficient cash for margin + commission", positions: 1},
		"cash for the commission": {before: []OpenInput{at("BCO", 99000)}, in: with(plan("long", 95), func(in *OpenInput) { in.Commission = 1 }),
			limit: "trade", refusal: "cash", reason: "insufficient cash for margin + commission", positions: 1},
		"halt": {halt: true, in: plan("long", 95), refusal: "halted"},
	} {
		t.Run(name, func(t *testing.T) {
			d := setup(t, 10000)
			for i, in := range c.before {
				mustOpen(t, d, fmt.Sprint("before", i), in)
			}
			if c.mark > 0 {
				if err := Mark(ctx, d, "mark", map[string]float64{"WTI": c.mark}, t0); err != nil {
					t.Fatal(err)
				}
			}
			if c.halt {
				if err := Halt(ctx, d, "halt", "test", t0); err != nil {
					t.Fatal(err)
				}
			}
			free, before := cash(t, d), dump(t, d)
			p := mustPreview(t, d, c.in)
			if dump(t, d) != before {
				t.Error("the preview wrote to the ledger")
			}
			if p.FreeCash != free || p.LockedOnInstrument != c.locked || p.OpenPositions != c.positions || p.MaxPositions != c.in.MaxPositions {
				t.Errorf("account %+v", p)
			}
			if (p.Refusal == nil) != (c.refusal == "") || p.Refusal != nil && *p.Refusal != c.refusal {
				t.Fatalf("refusal %v, want %q", p.Refusal, c.refusal)
			}
			if sized := c.limit != ""; (p.Size != nil) != sized || (p.Locked != nil) != sized || (p.LimitPct != nil) != sized || (p.Limit != nil) != sized ||
				sized && *p.Limit != c.limit || (p.Plan != nil) != (c.refusal == "") || (p.LossPerPercent != nil) != (c.refusal == "") {
				t.Fatalf("preview %+v", p)
			}

			wish := c.in
			wish.Notional = math.MaxFloat64
			id, err := Open(ctx, d, "booking", wish, t0)
			if c.refusal == "halted" {
				if !errors.Is(err, ErrHalted) {
					t.Fatalf("the booking gives %v", err)
				}
				return
			}
			if c.refusal != "" {
				if !errors.Is(err, ErrRefused) || count(t, d, `SELECT count(*) FROM ledger_journal WHERE action='skip' AND reason='`+c.reason+`'`) != 1 {
					t.Fatalf("the booking gives %v, want %q", err, c.reason)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var size, locked, entry, units float64
			if err := d.QueryRowContext(ctx, `SELECT notional, margin, entry_price, units FROM ledger_positions WHERE id=?`, id).Scan(&size, &locked, &entry, &units); err != nil {
				t.Fatal(err)
			}
			if *p.Size != size || *p.Locked != locked || p.Plan.Loss != c.in.Commission+math.Abs(entry-c.in.Stop)*units {
				t.Errorf("preview size %v, locked %v, loss %v; booked size %v, locked %v, entry %v, units %v", *p.Size, *p.Locked, p.Plan.Loss, size, locked, entry, units)
			}
			near(t, "loss for 1%", *p.LossPerPercent, size/100)
			near(t, "loss in percent", p.Plan.LossPct, p.Plan.Loss/p.Equity*100)
			near(t, "free cash after the booking", cash(t, d), free-locked-c.in.Commission)
		})
	}
}

func TestPreviewShowsTheLossOfEachStop(t *testing.T) {
	d := setup(t, 10000)
	for stop, loss := range map[float64]float64{99.5: 10, 99: 20, 98: 40, 95: 100} {
		for _, in := range []OpenInput{plan("long", stop), plan("short", 200-stop)} {
			in.RiskPct = 2
			p := mustPreview(t, d, in)
			near(t, "size", *p.Size, 2000)
			near(t, "locked", *p.Locked, 200)
			near(t, in.Side+" loss", p.Plan.Loss, loss)
			near(t, in.Side+" share", p.Plan.LossPct, loss/100)
		}
	}
}

// The commission counts once. A bar that opens beyond the stop closes at its open and loses more than the preview.
func TestPreviewLossEqualsTheChangeOfTheCash(t *testing.T) {
	for _, side := range []string{"long", "short"} {
		for _, gap := range []bool{false, true} {
			d := setup(t, 10000)
			in, bar := plan(side, 97), Bar{Time: t0.Add(time.Hour), Open: 99, High: 99.5, Low: 96}
			if gap {
				bar.Open, bar.High = 96.5, 96.6
			}
			if side == "short" {
				in.Stop, bar.Open, bar.High, bar.Low = 103, 200-bar.Open, 200-bar.Low, 200-bar.High
			}
			in.Spread, in.Commission = 0.3, 2
			loss := mustPreview(t, d, in).Plan.Loss
			near(t, "loss", loss, 35) // 10 units lose 3.3 each, and the commission is 2
			in.Notional = math.MaxFloat64
			if closed, err := Fill(ctx, d, "fill", mustOpen(t, d, "open", in), bar); err != nil || !closed {
				t.Fatal(closed, err)
			}
			if change := 10000 - cash(t, d); gap {
				near(t, side+" change with a jump", change, 40)
			} else {
				near(t, side+" change", change, loss)
			}
		}
	}
}

func TestPreviewSaysThatTheTradeCanCloseBeforeTheStop(t *testing.T) {
	d := setup(t, 10000)
	for stop, want := range map[float64]bool{90.01: false, 90: true, 89.99: true} {
		for _, in := range []OpenInput{plan("long", stop), plan("short", 200-stop)} {
			in.Commission = 2 // does not count, as in the margin rule of the ledger
			if p := mustPreview(t, d, in); p.Plan.CanCloseBeforeStop != want {
				t.Errorf("%s, stop %v: %v with a loss of %v and %v locked", in.Side, in.Stop, !want, p.Plan.Loss, *p.Locked)
			}
		}
	}
}

func TestPreviewWithoutAPlanOrAnAccount(t *testing.T) {
	d := setup(t, 10000)
	p := mustPreview(t, d, OpenInput{Instrument: "WTI", Leverage: 10, RiskPct: 1, MaxPositions: 3})
	if p.Plan != nil || p.Refusal != nil || p.Size == nil || *p.Size != 1000 || *p.LossPerPercent != 10 || !p.At.Equal(t0) {
		t.Errorf("without a plan: %+v", p)
	}
	if _, err := Preview(ctx, d, plan("long", 101), t0); !errors.Is(err, ErrSide) {
		t.Errorf("a stop on the wrong side: %v", err)
	}
	if _, err := Preview(ctx, testutil.DB(t), plan("long", 95), t0); !errors.Is(err, ErrNoAccount) {
		t.Errorf("without an account: %v", err)
	}
}

func TestPreviewAnswersDuringAWrite(t *testing.T) {
	d := setup(t, 10000)
	tx, err := d.BeginTx(ctx, nil) // holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE ledger_account SET cash = 1`); err != nil {
		t.Fatal(err)
	}
	if p := mustPreview(t, d, plan("long", 95)); p.FreeCash != 10000 {
		t.Errorf("free cash %v, want the last committed 10000", p.FreeCash)
	}
}

// wholeStore renders every row of every table. It leaves out the columns whose default is the clock of the database.
func wholeStore(t *testing.T, d *sql.DB) string {
	t.Helper()
	text := func(q string, args ...any) (out string) {
		t.Helper()
		if err := d.QueryRowContext(ctx, q, args...).Scan(&out); err != nil {
			t.Fatal(q, err)
		}
		return out
	}
	rows, err := d.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		cols := text(`SELECT group_concat('quote("' || name || '")', '||'',''||') FROM pragma_table_info(?) WHERE coalesce(dflt_value, '') NOT LIKE '%now%'`, table)
		out += table + "\n" + text(`SELECT coalesce(group_concat(line, char(10)), '') FROM (SELECT `+cols+` AS line FROM "`+table+`" ORDER BY 1)`) + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPreviewsBetweenBookingsChangeNothing(t *testing.T) {
	m5 := "M5"
	sized := func(side string, stop, allocation float64) OpenInput {
		in := plan(side, stop)
		in.Notional, in.Granularity, in.AllocationPct = 5000, &m5, allocation
		return in
	}
	refused := func(err error) error {
		if !errors.Is(err, ErrRefused) {
			return fmt.Errorf("want ErrRefused, got %v", err)
		}
		return nil
	}
	open := func(d *sql.DB, key string, in OpenInput) error { _, err := Open(ctx, d, key, in, t0); return err }
	steps := []func(d *sql.DB) error{
		func(d *sql.DB) error { return open(d, "a", sized("long", 95, 0)) },
		func(d *sql.DB) error { return open(d, "b", sized("short", 105, 1.5)) },
		func(d *sql.DB) error { return refused(open(d, "c", sized("long", 95, 1))) },
		func(d *sql.DB) error {
			_, err := MarkCombo(ctx, d, "mark", "WTI", "M5", 99, 20, 3, t0, t0.Add(5*time.Minute))
			return err
		},
		func(d *sql.DB) error {
			_, err := ClosePartial(ctx, d, "part", 1, 3, 101, "target", t0.Add(time.Hour))
			return err
		},
		func(d *sql.DB) error {
			_, err := Fill(ctx, d, "fill", 2, Bar{Time: t0.Add(2 * time.Hour), Open: 104, High: 106, Low: 103})
			return err
		},
		func(d *sql.DB) error { return Halt(ctx, d, "halt", "test", t0.Add(3*time.Hour)) },
		func(d *sql.DB) error { return ResetHalt(ctx, d, "reset", t0.Add(4*time.Hour)) },
		func(d *sql.DB) error { return open(d, "d", sized("long", 95, 0)) },
	}
	run := func(between func(d *sql.DB)) string {
		d := setup(t, 10000)
		between(d)
		for i, step := range steps {
			if err := step(d); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			between(d)
		}
		return wholeStore(t, d)
	}
	without := run(func(*sql.DB) {})
	with := run(func(d *sql.DB) {
		mustPreview(t, d, sized("long", 95, 1))
		mustPreview(t, d, OpenInput{Instrument: "WTI", Leverage: 10, RiskPct: 1})
	})
	if with != without {
		t.Errorf("with previews:\n%s\nwithout:\n%s", with, without)
	}
}
