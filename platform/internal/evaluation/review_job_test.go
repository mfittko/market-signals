package evaluation

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// saturday is a due time.
var saturday = time.Date(2026, 1, 10, 6, 0, 0, 0, time.UTC)

// goBot stores settings with which the job runs and sends messages. The settings check refuses the pairs of the test
// trades, so vals go straight into the table.
func goBot(t *testing.T, d *sql.DB, vals map[string]any) {
	t.Helper()
	set(t, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true})
	set(t, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): "go"})
	for k, v := range vals {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, d, "INSERT INTO settings(key,value,revision) VALUES(?,?,1)", k, string(raw))
	}
}

func set(t *testing.T, d *sql.DB, o settings.Origin, patch map[string]any) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), d, o, patch, nil); err != nil {
		t.Fatal(err)
	}
}

func tick(t *testing.T, d *sql.DB, now time.Time) {
	t.Helper()
	if err := reviewTick(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
}

// texts returns the first column of a query in its order.
func texts(t *testing.T, d *sql.DB, query string) []string {
	t.Helper()
	rows, err := d.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// dues lists the stored due times, oldest first. The cast keeps the stored text.
func dues(t *testing.T, d *sql.DB) []string {
	t.Helper()
	return texts(t, d, "SELECT CAST(due_at AS TEXT) FROM strategy_reviews ORDER BY due_at")
}

func messages(t *testing.T, d *sql.DB) []string {
	t.Helper()
	return texts(t, d, "SELECT event->>'$.message' FROM alert_deliveries ORDER BY alert_id")
}

func TestOneReviewPerDueTime(t *testing.T) {
	d := seeded(t)
	goBot(t, d, map[string]any{})
	var want []string
	for _, tc := range []struct {
		name string
		now  time.Time
		due  time.Time // zero when the tick stores nothing
	}{
		{"first start before the due time", saturday.Add(-time.Microsecond), saturday.AddDate(0, 0, -7)},
		{"at the due time", saturday, saturday},
		{"repeated tick", saturday, time.Time{}},
		{"next hour", saturday.Add(time.Hour), time.Time{}},
		{"end of the week", saturday.AddDate(0, 0, 7).Add(-time.Second), time.Time{}},
		{"Saturday 06:00 of a zone east of UTC", time.Date(2026, 1, 17, 6, 0, 0, 0, time.FixedZone("", 3600)), time.Time{}},
		{"after three missed weeks", saturday.AddDate(0, 0, 24), saturday.AddDate(0, 0, 21)},
		{"clock set back", saturday.AddDate(0, 0, 8), time.Time{}},
	} {
		tick(t, d, tc.now)
		if !tc.due.IsZero() {
			want = append(want, db.TS(tc.due))
		}
		if got := dues(t, d); !slices.Equal(got, want) || len(messages(t, d)) != len(want) {
			t.Fatalf("%s: reviews %v, %d messages, want %v", tc.name, got, len(messages(t, d)), want)
		}
	}
	// Two runs that both computed the review store it once.
	due, now := saturday.AddDate(0, 0, 28), saturday.AddDate(0, 0, 29)
	for i, text := range []string{"first", "second"} {
		if err := storeReview(t.Context(), d, due, now.Add(time.Duration(i)*time.Hour), Review{Entries: []ReviewEntry{}}, text); err != nil {
			t.Fatal(err)
		}
	}
	if got := messages(t, d); len(dues(t, d)) != len(want)+1 || got[len(got)-1] != "first" || len(got) != len(want)+1 {
		t.Errorf("after two runs: reviews %v, messages %q", dues(t, d), got)
	}
}

func TestFailedQueueWriteLeavesNoReview(t *testing.T) {
	d := seeded(t)
	goBot(t, d, map[string]any{})
	exec(t, d, "CREATE TRIGGER boom BEFORE INSERT ON alert_deliveries BEGIN SELECT RAISE(ABORT, 'boom'); END")
	if err := reviewTick(t.Context(), d, saturday); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if r, m := dues(t, d), messages(t, d); len(r) != 0 || len(m) != 0 {
		t.Fatalf("after the failure: reviews %v, messages %q", r, m)
	}
	exec(t, d, "DROP TRIGGER boom")
	tick(t, d, saturday.Add(time.Hour))
	if r, m := dues(t, d), messages(t, d); len(r) != 1 || len(m) != 1 {
		t.Fatalf("next tick: reviews %v, messages %q", r, m)
	}
}

func TestReviewNeedsTheGoBotAndTheMessageNeedsPushover(t *testing.T) {
	d := seeded(t)
	none := func(name string) {
		t.Helper()
		if r, m := dues(t, d), messages(t, d); len(r) != 0 || len(m) != 0 {
			t.Fatalf("%s: reviews %v, messages %q", name, r, m)
		}
	}
	set(t, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true})
	tick(t, d, saturday)
	none("no owner")
	set(t, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): "node"})
	tick(t, d, saturday)
	none("node")
	set(t, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): "go"})
	exec(t, d, "ALTER TABLE settings RENAME TO hidden")
	if err := reviewTick(t.Context(), d, saturday); err == nil {
		t.Error("no error without the settings")
	}
	none("failed settings read")
	exec(t, d, "ALTER TABLE hidden RENAME TO settings")

	set(t, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": false})
	tick(t, d, saturday)
	set(t, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true})
	tick(t, d, saturday.Add(time.Hour)) // a stored review gets no message later
	if r, m := dues(t, d), messages(t, d); len(r) != 1 || len(m) != 0 {
		t.Errorf("Pushover off: reviews %v, messages %q", r, m)
	}
}

func TestReviewMessage(t *testing.T) {
	entry := func(name string, version int, verdict string) ReviewEntry {
		return ReviewEntry{Name: name, Version: version, Verdict: verdict}
	}
	of := func(entries ...ReviewEntry) Review { return Review{Entries: entries} }
	for _, tc := range []struct {
		name    string
		now     Review
		earlier []Review // newest first
		want    string
	}{
		{"no strategy", of(), nil, "Weekly strategy review: 0 keep, 0 watch, 0 retire, 0 too early"},
		{"first review", of(entry("A", 1, TooEarly)), nil, "Weekly strategy review: 0 keep, 0 watch, 0 retire, 1 too early"},
		{"no change", of(entry("A", 1, Watch), entry("B", 1, Keep)), []Review{of(entry("A", 1, Watch), entry("B", 1, Keep)), of(entry("A", 1, TooEarly))},
			"Weekly strategy review: 1 keep, 1 watch, 0 retire, 0 too early"},
		{"one change", of(entry("Trend", 3, Watch), entry("B", 1, Keep)), []Review{of(entry("Trend", 3, TooEarly), entry("B", 1, Keep))},
			"Weekly strategy review: 1 keep, 1 watch, 0 retire, 0 too early\nTrend v3: too early, now watch"},
		{"two changes", of(entry("A", 1, Retire), entry("B", 2, Keep), entry("C", 1, TooEarly)), []Review{of(entry("A", 1, Watch), entry("B", 2, Watch), entry("C", 1, TooEarly))},
			"Weekly strategy review: 1 keep, 0 watch, 1 retire, 1 too early\nA v1: watch, now retire\nB v2: watch, now keep"},
		{"new version", of(entry("A", 2, TooEarly)), []Review{of(entry("A", 1, Keep))}, "Weekly strategy review: 0 keep, 0 watch, 0 retire, 1 too early"},
		{"version that returns", of(entry("A", 1, Watch)), []Review{of(entry("A", 2, TooEarly)), of(entry("A", 1, Keep))},
			"Weekly strategy review: 0 keep, 1 watch, 0 retire, 0 too early\nA v1: keep, now watch"},
	} {
		if got := reviewMessage(tc.now, tc.earlier); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// contents is every row of the tables that a review must not write.
func contents(t *testing.T, d *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range texts(t, d, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT IN ('strategy_reviews','alert_deliveries')") {
		cols := texts(t, d, fmt.Sprintf("SELECT 'quote(\"'||name||'\")' FROM pragma_table_info('%s') ORDER BY cid", table))
		out[table] = texts(t, d, fmt.Sprintf("SELECT %s FROM %s ORDER BY 1", strings.Join(cols, "||','||"), table))
	}
	return out
}

func TestStoredReviewsHoldTheirEvidence(t *testing.T) {
	w := newWalk(t)
	goBot(t, w.d, w.vals)
	week := 0
	next := func(verdict, message string) (reset *string, e ReviewEntry) {
		t.Helper()
		before := contents(t, w.d)
		if len(before["strategies"]) == 0 || len(before["ledger_account"]) == 0 || len(before["settings"]) == 0 || before["model_spend"] != nil {
			t.Fatal("the tables to compare are not as expected")
		}
		now := saturday.AddDate(0, 0, 7*week).Add(90 * time.Minute)
		week++
		tick(t, w.d, now)
		if !reflect.DeepEqual(contents(t, w.d), before) {
			t.Error("the review changed another table")
		}
		var at time.Time
		var raw, event string
		if err := w.d.QueryRow("SELECT reviewed_at, CAST(balance_reset_at AS TEXT), entries FROM strategy_reviews ORDER BY due_at DESC").Scan(&at, &reset, &raw); err != nil {
			t.Fatal(err)
		}
		var entries []ReviewEntry
		if err := json.Unmarshal([]byte(raw), &entries); err != nil || len(entries) != 1 || !at.Equal(now) {
			t.Fatalf("review at %v: %s (%v)", at, raw, err)
		}
		e = entries[0]
		if again, _ := e.Decision.verdict(); e.Verdict != verdict || again != verdict {
			t.Errorf("stored verdict %q, from its numbers %q, want %q", e.Verdict, again, verdict)
		}
		if err := w.d.QueryRow("SELECT event FROM alert_deliveries ORDER BY alert_id DESC").Scan(&event); err != nil {
			t.Fatal(err)
		}
		var ev alert.Event
		if err := json.Unmarshal([]byte(event), &ev); err != nil {
			t.Fatal(err)
		}
		if want := (alert.Event{Kind: "strategy-review", Timeframe: "H24", BarTime: now, Message: message}); ev != want {
			t.Errorf("message %+v\nwant %+v", ev, want)
		}
		return reset, e
	}
	w.to(59, 0.4)
	next(TooEarly, "Weekly strategy review: 0 keep, 0 watch, 0 retire, 1 too early")
	w.to(60, 0.4)
	_, first := next(Keep, "Weekly strategy review: 1 keep, 0 watch, 0 retire, 0 too early\nA v1: too early, now keep")
	w.to(61, 0.4)
	exec(t, w.d, "UPDATE ledger_trades SET realized=-1e6 WHERE id=61") // the current numbers alone would give watch
	reset, kept := next(Keep, "Weekly strategy review: 1 keep, 0 watch, 0 retire, 0 too early")
	if first.Decision == nil || !reflect.DeepEqual(kept.Decision, first.Decision) || kept.Days != 61 || reset != nil || w.fresh() != Watch {
		t.Errorf("kept entry %+v, reset %v, fresh verdict %s", kept, reset, w.fresh())
	}
	resetAt := hour(60, 20).Add(123456 * time.Microsecond)
	if err := ledger.ResetBalance(t.Context(), w.d, "reset", resetAt); err != nil {
		t.Fatal(err)
	}
	if reset, _ := next(TooEarly, "Weekly strategy review: 0 keep, 0 watch, 0 retire, 1 too early\nA v1: keep, now too early"); reset == nil || *reset != db.TS(resetAt) {
		t.Errorf("reset %v", reset)
	}
	// The stored reset time must equal the one in the ledger, or the next review drops the decision.
	w.to(121, 0.4)
	_, first = next(Keep, "Weekly strategy review: 1 keep, 0 watch, 0 retire, 0 too early\nA v1: too early, now keep")
	w.to(122, 0.4)
	exec(t, w.d, "UPDATE ledger_trades SET realized=-1e6 WHERE id=122")
	reset, kept = next(Keep, "Weekly strategy review: 1 keep, 0 watch, 0 retire, 0 too early")
	if first.Decision == nil || first.Decision.Days != 60 || !reflect.DeepEqual(kept.Decision, first.Decision) || kept.Days != 61 ||
		reset == nil || *reset != db.TS(resetAt) || w.fresh() != Watch {
		t.Errorf("kept entry after the reset %+v, reset %v, fresh verdict %s", kept, reset, w.fresh())
	}
}

func TestUnreadableEarlierReviewStoresNothing(t *testing.T) {
	d := seeded(t)
	goBot(t, d, map[string]any{})
	exec(t, d, `INSERT INTO strategy_reviews VALUES(?,?,NULL,'{}')`, db.TS(saturday), db.TS(saturday))
	if err := reviewTick(t.Context(), d, saturday.AddDate(0, 0, 7)); err == nil || len(dues(t, d)) != 1 {
		t.Errorf("err = %v, reviews %v", err, dues(t, d))
	}
}

// The clock of the bubble starts on Saturday 2000-01-01 at 00:00 UTC, six hours before a due time.
func TestRunReviewsChecksAtOnceAndEveryInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := seeded(t)
		goBot(t, d, map[string]any{})
		exec(t, d, "CREATE TRIGGER boom BEFORE INSERT ON strategy_reviews BEGIN SELECT RAISE(ABORT, 'boom'); END")
		var log strings.Builder
		done := make(chan struct{})
		go func() {
			defer close(done)
			RunReviews(t.Context(), d, slog.New(slog.NewTextHandler(&log, nil)), time.Hour)
		}()
		synctest.Wait()
		if len(dues(t, d)) != 0 || strings.Count(log.String(), "boom") != 1 {
			t.Fatalf("at the start: reviews %v, log %q", dues(t, d), log.String())
		}
		exec(t, d, "DROP TRIGGER boom")
		for _, step := range []struct {
			wait time.Duration
			want int
		}{{61 * time.Minute, 1}, {4 * time.Hour, 1}, {time.Hour, 2}} {
			time.Sleep(step.wait)
			synctest.Wait()
			if got := dues(t, d); len(got) != step.want {
				t.Fatalf("at %v: reviews %v, want %d", time.Now().UTC(), got, step.want)
			}
		}
		if strings.Count(log.String(), "level=ERROR") != 1 {
			t.Errorf("log %q", log.String())
		}
		t.Cleanup(func() { <-done }) // the context of the test ends before its cleanups run
	})
}
