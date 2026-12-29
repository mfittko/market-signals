package rules

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

var start = time.Date(2026, 1, 5, 10, 6, 0, 0, time.UTC)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func only(t *testing.T, s Store) Rule {
	t.Helper()
	list, err := s.List(t.Context())
	check(t, err)
	if len(list) != 1 {
		t.Fatalf("rules: %+v", list)
	}
	return list[0]
}

func evaluatedTo(t *testing.T, s Store) time.Time {
	t.Helper()
	var at time.Time
	check(t, s.DB.QueryRow(`SELECT evaluated_to FROM alert_rules`).Scan(&at))
	return at
}

func sample() domain.Rule {
	return domain.Rule{Version: 1, Instrument: "WTICO/USD", Timeframe: "M5", CooldownBars: 7, Mode: "repeat",
		ExpiresAt: start.Add(24*time.Hour + 123456*time.Microsecond), Conditions: []domain.Condition{
			{Kind: "close_beyond", Dir: "below", Level: 91.69},
			{Kind: "atr_distance", Reference: "level", Level: 90.5, Comparator: "<=", Threshold: -1.25},
			{Kind: "rsi", Comparator: ">=", Threshold: 0},
			{Kind: "fresh_flip", Filter: "sell"},
		}}
}

func TestRuleKeepsEveryFieldAcrossReplaceAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "rules.db")
	open := func() *sql.DB {
		d, err := db.Open(ctx, path)
		check(t, err)
		t.Cleanup(func() { d.Close() })
		check(t, db.MigrateSQLite(ctx, d, migrations.SQLite))
		return d
	}
	now := start
	s := Store{DB: open(), Now: func() time.Time { return now }}
	id, err := s.Create(ctx, sample())
	check(t, err)
	if got := only(t, s); got.ID != id || !reflect.DeepEqual(got.Rule, sample()) || got.Muted || got.State != "active" || got.LastFire != nil {
		t.Fatalf("created: %+v", got)
	}
	if at := evaluatedTo(t, s); !at.Equal(start) {
		t.Fatalf("evaluated_to after create: %v", at)
	}

	check(t, s.SetMuted(ctx, id, true))
	now = start.Add(time.Hour)
	next := sample()
	next.CooldownBars, next.Mode, next.ExpiresAt = 0, "once", start.Add(48*time.Hour)
	next.Conditions = []domain.Condition{
		{Kind: "price_cross", Dir: "up", Level: 95},
		{Kind: "ema_position", Dir: "above", Reference: "ema200"},
		{Kind: "volume_ratio", Comparator: ">=", Threshold: 1.5},
		{Kind: "extreme_distance", Reference: "high", Threshold: 0.5},
	}
	_, err = s.DB.Exec(`UPDATE alert_rules SET reason = 'waiting for data'`)
	check(t, err)
	check(t, s.Replace(ctx, id, next))
	check(t, s.DB.Close())

	s.DB = open()
	if got := only(t, s); got.ID != id || !reflect.DeepEqual(got.Rule, next) || !got.Muted || got.State != "muted" {
		t.Fatalf("replaced and reopened: %+v", got)
	}
	var reason string
	check(t, s.DB.QueryRow(`SELECT reason FROM alert_rules`).Scan(&reason))
	if at := evaluatedTo(t, s); !at.Equal(now) || reason != "" {
		t.Fatalf("evaluated_to %v and reason %q after replace", at, reason)
	}
}

func TestUnmuteMovesEvaluatedToAndARepeatDoesNot(t *testing.T) {
	ctx := t.Context()
	now := start
	s := Store{DB: testutil.DB(t), Now: func() time.Time { return now }}
	id, err := s.Create(ctx, sample())
	check(t, err)
	now = start.Add(time.Hour)
	check(t, s.SetMuted(ctx, id, false))
	if at := evaluatedTo(t, s); !at.Equal(start) {
		t.Fatalf("unmute of an active rule moved evaluated_to to %v", at)
	}
	check(t, s.SetMuted(ctx, id, true))
	now = start.Add(2 * time.Hour)
	check(t, s.SetMuted(ctx, id, false))
	if at := evaluatedTo(t, s); !at.Equal(now) || only(t, s).State != "active" {
		t.Fatalf("evaluated_to after unmute: %v", at)
	}
}

func TestTheMarkOfTheCopilotEndsWithTheNextSwitch(t *testing.T) {
	ctx := t.Context()
	s := Store{DB: testutil.DB(t), Now: func() time.Time { return start }}
	watch := func(pairs string) {
		t.Helper()
		_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"watchers": pairs}, nil)
		check(t, err)
	}
	watch("WTICO/USD|M5")
	id, err := s.Create(ctx, sample())
	check(t, err)
	byCopilot := func() {
		t.Helper()
		check(t, db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.SetMutedTx(ctx, tx, id, true, MutedByCopilot) }))
	}
	see := func(step string, marked bool, state, reason string) {
		t.Helper()
		if r := only(t, s); r.MutedByCopilot != marked || r.State != state || r.Reason != reason {
			t.Fatalf("%s: marked %v, %s, reason %q", step, r.MutedByCopilot, r.State, r.Reason)
		}
	}
	byCopilot()
	see("muted by the copilot", true, "muted", MutedByCopilot)
	check(t, s.SetMuted(ctx, id, true))
	see("a repeated mute", true, "muted", MutedByCopilot)
	check(t, s.Replace(ctx, id, sample()))
	see("an edit", true, "muted", MutedByCopilot)
	watch("EUR/USD|M5")
	see("a pair that is not watched", true, "muted", "pair not watched")
	watch("WTICO/USD|M5")
	check(t, s.SetMuted(ctx, id, false))
	see("unmute", false, "active", "")
	check(t, s.SetMuted(ctx, id, true))
	see("mute by the operator", false, "muted", "")
	byCopilot() // the rule is already muted
	see("a mute that changes nothing", false, "muted", "")

	// an edit starts a fired rule again
	_, err = s.DB.Exec(`UPDATE alert_rules SET reason = ?`, fired)
	check(t, err)
	check(t, s.Replace(ctx, id, sample()))
	see("an edit of a fired rule", false, "muted", "")
}

// A write that waits for the lock must not date itself before a bar that closed during the wait.
func TestWritesReadTheClockInsideTheTransaction(t *testing.T) {
	d := testutil.DB(t)
	s := Store{DB: d, Now: func() time.Time {
		ctx := t.Context()
		probe, err := d.Conn(ctx)
		check(t, err)
		defer probe.Close()
		_, err = probe.ExecContext(ctx, `PRAGMA busy_timeout = 0`)
		check(t, err)
		defer probe.ExecContext(ctx, `PRAGMA busy_timeout = 10000`)
		_, err = probe.ExecContext(ctx, `BEGIN IMMEDIATE`)
		if err == nil {
			_, _ = probe.ExecContext(ctx, `ROLLBACK`)
			t.Fatal("the clock was read without the write lock")
		}
		var busy *sqlite.Error
		if !errors.As(err, &busy) || busy.Code() != sqlite3.SQLITE_BUSY {
			t.Fatalf("lock probe: want SQLITE_BUSY, got %v", err)
		}
		return start
	}}
	id, err := s.Create(t.Context(), sample())
	check(t, err)
	check(t, s.Replace(t.Context(), id, sample()))
	check(t, s.SetMuted(t.Context(), id, true))
}

func TestListShowsTheNewestFireAndDeleteRemovesTheFires(t *testing.T) {
	ctx := t.Context()
	s := Store{DB: testutil.DB(t), Now: func() time.Time { return start }}
	id, err := s.Create(ctx, sample())
	check(t, err)
	for i, price := range []float64{91.5, 91.25, 91.6} {
		bar := start.Add(time.Duration([]int{5, 10, 0}[i]) * time.Minute)
		_, err := s.DB.Exec(`INSERT INTO alert_rule_fires (rule_id, bar_time, close) VALUES (?, ?, ?)`, id, db.TS(bar), price)
		check(t, err)
	}
	if f := only(t, s).LastFire; f == nil || !f.BarTime.Equal(start.Add(10*time.Minute)) || f.Close != 91.25 {
		t.Fatalf("last fire: %+v", f)
	}
	check(t, s.Delete(ctx, id))
	var fires int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM alert_rule_fires`).Scan(&fires))
	if fires != 0 {
		t.Fatalf("%d fires of a deleted rule", fires)
	}
	if err := s.Delete(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	again, err := s.Create(ctx, sample())
	check(t, err)
	if again == id {
		t.Fatal("a new rule got the id of a deleted rule")
	}
}

func TestListRefusesUnreadableConditions(t *testing.T) {
	s := Store{DB: testutil.DB(t), Now: func() time.Time { return start }}
	_, err := s.Create(t.Context(), sample())
	check(t, err)
	_, err = s.DB.Exec(`UPDATE alert_rules SET conditions = '{}'`)
	check(t, err)
	if _, err := s.List(t.Context()); err == nil {
		t.Fatal("conditions that are no list were read")
	}
}
