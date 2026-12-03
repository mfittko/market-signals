package alert

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestEventIDUsesUTC(t *testing.T) {
	bar := time.Date(2026, 9, 30, 12, 0, 0, 0, time.FixedZone("CEST", 2*3600))
	if got := testEvent(bar).ID(); got != "WTICO/USD|M5|2026-09-30T10:00:00Z|supertrend-flip" {
		t.Fatal(got)
	}
}

func TestEnqueueWritesOnlyWithTheCallerTransaction(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	count := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM alert_deliveries`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ev := testEvent(time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC))
	// PUSHOVER_ENABLED unset means off
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Enqueue(ctx, tx, ev) }); err != nil || count() != 0 {
		t.Fatal(err, count())
	}
	enablePushover(t, pool, "1")

	rollback := errors.New("caller rolls back")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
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

	enablePushover(t, pool, "0")
	other := ev
	other.Kind = "volume-impulse"
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Enqueue(ctx, tx, other) }); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("a disabled adapter got a row: %d rows", n)
	}
}
