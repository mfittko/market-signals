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

// Postgres refuses an empty IN list, so its run fails if the empty-names guard is removed.
func TestClaimWithNoAdapterChangesNoRow(t *testing.T) { onBoth(t, claimWithNoAdapter) }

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
