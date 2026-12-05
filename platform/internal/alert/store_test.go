package alert

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestEventIDUsesUTC(t *testing.T) {
	bar := time.Date(2026, 9, 30, 12, 0, 0, 0, time.FixedZone("CEST", 2*3600))
	if got := testEvent(bar).ID(); got != "WTICO/USD|M5|2026-09-30T10:00:00Z|supertrend-flip" {
		t.Fatal(got)
	}
}

func TestEnqueueWritesOnlyWithTheCallerTransaction(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	count := func() int {
		var n int
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM alert_deliveries`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ev := testEvent(time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC))
	// PUSHOVER_ENABLED unset means off
	if err := db.Write(ctx, pool, func(tx *sql.Tx) error { return Enqueue(ctx, tx, ev) }); err != nil || count() != 0 {
		t.Fatal(err, count())
	}
	enablePushover(t, pool, "1")

	rollback := errors.New("caller rolls back")
	if err := db.Write(ctx, pool, func(tx *sql.Tx) error {
		if err := Enqueue(ctx, tx, ev); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d rows after a rollback", n)
	}

	enqueue(t, pool, ev)
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "pending" || r.attempts != 0 || count() != 1 {
		t.Fatalf("row %+v, %d rows", r, count())
	}
	enqueue(t, pool, ev)
	if n := count(); n != 1 {
		t.Fatalf("a repeated event added a row: %d rows", n)
	}

	// PUSHOVER_ENABLED is on for true and "1", off for every other stored form
	for i, c := range []struct {
		on   any
		raw  string // a hand edit: the settings schema refuses "" and a value that is not JSON
		rows int
	}{{true, "", 1}, {"1", "", 1}, {"0", "", 0}, {false, "", 0}, {nil, `""`, 0}, {nil, `not json`, 0}} {
		if c.raw != "" {
			if _, err := pool.ExecContext(ctx, `UPDATE settings SET value = $1 WHERE key = 'PUSHOVER_ENABLED'`, c.raw); err != nil {
				t.Fatal(err)
			}
		} else {
			enablePushover(t, pool, c.on)
		}
		other := ev
		other.Kind = fmt.Sprintf("form-%d", i)
		before := count()
		if err := db.Write(ctx, pool, func(tx *sql.Tx) error { return Enqueue(ctx, tx, other) }); err != nil {
			t.Fatal(err)
		}
		if n := count() - before; n != c.rows {
			t.Fatalf("PUSHOVER_ENABLED %#v %s: %d new rows, want %d", c.on, c.raw, n, c.rows)
		}
		if c.rows == 1 {
			if r := row(t, pool, other.ID(), PushoverName); r.status != "pending" {
				t.Fatalf("PUSHOVER_ENABLED %#v: row %+v", c.on, r)
			}
		}
	}
}

// With no adapter name, claim returns no delivery and leaves the row pending.
func TestClaimWithNoAdapterChangesNoRow(t *testing.T) { claimWithNoAdapter(t, testutil.DB(t)) }

func claimWithNoAdapter(t *testing.T, pool *sql.DB) {
	clk := newClock()
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	if c, err := claim(context.Background(), pool, clk.now(), nil); c != nil || err != nil {
		t.Fatal(c, err)
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "pending" || r.attempts != 0 {
		t.Fatalf("row %+v", r)
	}
}

// Neither insert order nor alert_id order matches the due order, so the test fails if ORDER BY is dropped.
func TestClaimTakesTheOldestDueRowFirst(t *testing.T) {
	claimTakesTheOldestDueRowFirst(t, testutil.DB(t))
}

func claimTakesTheOldestDueRowFirst(t *testing.T, pool *sql.DB) {
	ctx := context.Background()
	clk := newClock()
	now := clk.now()
	var want []string
	for _, c := range []struct {
		kind string
		due  time.Duration
	}{{"kind-m", -10 * time.Second}, {"kind-a", -10 * time.Second}, {"kind-z", -60 * time.Second}} {
		ev := testEvent(now)
		ev.Kind = c.kind
		enqueue(t, pool, ev)
		if _, err := pool.ExecContext(ctx, `UPDATE alert_deliveries SET next_attempt_at = $1 WHERE alert_id = $2`,
			db.TS(now.Add(c.due)), ev.ID()); err != nil {
			t.Fatal(err)
		}
		want = append(want, ev.ID())
	}
	// the oldest row first, then the tie on next_attempt_at broken by alert_id
	want = []string{want[2], want[1], want[0]}
	for i, id := range want {
		c, err := claim(ctx, pool, now, []string{PushoverName})
		if err != nil || c == nil || c.alertID != id {
			t.Fatalf("claim %d: %+v %v, want %s", i, c, err, id)
		}
	}
	if c, err := claim(ctx, pool, now, []string{PushoverName}); c != nil || err != nil {
		t.Fatal("a leased row was claimed again:", c, err)
	}
}
