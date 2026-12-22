package scheduler

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

// With no settings the runner cycles M5 only. k is the M5 bucket that starts at 12:00, and tick(b) is 50 s after the
// in-phase minute of bucket b (minute 1, 6, 11, ...).
var k = Bucket(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), 5)

func tick(b int64) time.Time { return nextTick(time.Unix(b*5*60, 0).UTC().Add(time.Minute)) }

func seq(from, to int64) []int64 {
	var out []int64
	for b := from; b <= to; b++ {
		out = append(out, b)
	}
	return out
}

type recorder struct {
	mu     sync.Mutex
	cycles []Cycle
}

func (r *recorder) hook() Hook {
	return Hook{Name: "record", Run: func(_ context.Context, c Cycle) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cycles = append(r.cycles, c)
		return nil
	}}
}

func (r *recorder) buckets() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int64
	for _, c := range r.cycles {
		out = append(out, c.Bucket)
	}
	return out
}

func TestBoundedReturnsAPanicAsAnError(t *testing.T) {
	if err := Bounded(t.Context(), func() error { panic("boom") }); err == nil || err.Error() != "panic: boom" {
		t.Fatalf("error %v", err)
	}
}

func newRunner(d *sql.DB, hooks ...Hook) (*Runner, *bytes.Buffer) {
	var log bytes.Buffer
	return &Runner{DB: d, Hooks: hooks, Log: slog.New(slog.NewTextHandler(&log, nil))}, &log
}

type cursor struct {
	minutes         int
	bucket          int64
	finished        bool
	outcome, detail string
}

func readCursor(t *testing.T, d *sql.DB, gran string) cursor {
	t.Helper()
	var c cursor
	if err := d.QueryRow(`SELECT minutes, bucket, finished_at IS NOT NULL, COALESCE(outcome, ''), COALESCE(detail, '')
		FROM cycle_cursor WHERE granularity = ?`, gran).Scan(&c.minutes, &c.bucket, &c.finished, &c.outcome, &c.detail); err != nil {
		t.Fatal(err)
	}
	return c
}

// seed stores a cursor row; finished false is a cycle that crashed before its finish write.
func seed(t *testing.T, d *sql.DB, gran string, minutes int, bucket int64, finished bool) {
	t.Helper()
	at := db.TS(time.Unix(bucket*int64(minutes)*60, 0))
	var fin, outcome any
	if finished {
		fin, outcome = at, "ok"
	}
	if _, err := d.Exec(`INSERT INTO cycle_cursor (granularity, minutes, bucket, started_at, finished_at, outcome)
		VALUES (?, ?, ?, ?, ?, ?)`, gran, minutes, bucket, at, fin, outcome); err != nil {
		t.Fatal(err)
	}
}

func mustTick(t *testing.T, r *Runner, ctx context.Context, now time.Time) {
	t.Helper()
	if err := r.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	r.Wait()
}

func TestOverrunLosesNoBar(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	rec := &recorder{}
	release := make(chan struct{})
	block := Hook{Name: "block", Run: func(_ context.Context, c Cycle) error {
		if c.Bucket == k {
			<-release // ignores its context
		}
		return nil
	}}
	r, _ := newRunner(d, rec.hook(), block)

	if err := r.Tick(ctx, tick(k)); err != nil {
		t.Fatal(err)
	}
	for _, b := range []int64{k + 1, k + 2} { // two in-phase minutes pass while bucket k still runs
		if err := r.Tick(ctx, tick(b)); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	r.Wait()
	mustTick(t, r, ctx, tick(k+2).Add(time.Minute))

	if got, want := rec.buckets(), seq(k, k+2); !slices.Equal(got, want) {
		t.Fatalf("buckets %v, want %v", got, want)
	}
	if c := readCursor(t, d, "M5"); c.bucket != k+2 || !c.finished || c.outcome != "ok" {
		t.Fatalf("cursor %+v, want bucket k+2 finished ok", c)
	}
	start := time.Unix(k*5*60, 0).UTC()
	if c := rec.cycles[0]; c != (Cycle{Granularity: "M5", Minutes: 5, Bucket: k, Start: start, End: start.Add(5 * time.Minute), At: tick(k)}) {
		t.Fatalf("first cycle %+v", c)
	}
}

func TestRestartResumesFromTheCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cycles.db")
	first, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close() })
	if err := db.MigrateSQLite(ctx, first, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	before, _ := newRunner(first)
	mustTick(t, before, ctx, tick(k))
	if c := readCursor(t, first, "M5"); c.bucket != k || !c.finished || c.outcome != "ok" {
		t.Fatalf("cursor before restart %+v, want bucket k finished ok", c)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rec := &recorder{}
	r, _ := newRunner(d, rec.hook())

	mustTick(t, r, ctx, tick(k+3))
	if got, want := rec.buckets(), seq(k+1, k+3); !slices.Equal(got, want) {
		t.Fatalf("buckets %v, want %v", got, want)
	}
	mustTick(t, r, ctx, tick(k+3).Add(2*time.Minute)) // later in the same bucket
	mustTick(t, r, ctx, tick(k-1))                    // the clock jumped back before the cursor
	if got := rec.buckets(); len(got) != 3 {
		t.Fatalf("buckets %v after a same-bucket and a backward tick, want no new cycle", got)
	}
	if c := readCursor(t, d, "M5"); c.bucket != k+3 || !c.finished || c.outcome != "ok" {
		t.Fatalf("cursor %+v, want bucket k+3 ok", c)
	}
}

func TestLongOutageRunsOnlyTheNewest12Buckets(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	seed(t, d, "M5", 5, k, true)
	rec := &recorder{}
	r, log := newRunner(d, rec.hook())

	mustTick(t, r, ctx, tick(k+20))
	if got, want := rec.buckets(), seq(k+9, k+20); !slices.Equal(got, want) {
		t.Fatalf("buckets %v, want %v", got, want)
	}
	if !strings.Contains(log.String(), "skipped=8") {
		t.Fatalf("log %q does not report 8 skipped", log.String())
	}
	if c := readCursor(t, d, "M5"); c.bucket != k+20 || !c.finished || c.outcome != "ok" {
		t.Fatalf("cursor after outage %+v, want bucket k+20 finished ok", c)
	}
}

func TestDeadlineCancelsTheCycleAndRecordsIt(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	var cause error
	runs := 0
	wait := Hook{Name: "wait", Run: func(ctx context.Context, _ Cycle) error {
		runs++
		<-ctx.Done()
		cause = ctx.Err()
		return cause
	}}
	later := &recorder{}
	r, _ := newRunner(d, wait, later.hook())
	r.deadline = 20 * time.Millisecond

	mustTick(t, r, ctx, tick(k))
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Fatalf("hook context ended with %v, want the deadline", cause)
	}
	if got := later.buckets(); len(got) != 0 {
		t.Fatalf("hook ran after deadline: %v", got)
	}
	if c := readCursor(t, d, "M5"); c.bucket != k || !c.finished || c.outcome != "deadline" {
		t.Fatalf("cursor %+v, want bucket k finished with deadline", c)
	}
	mustTick(t, r, ctx, tick(k).Add(time.Minute))
	if runs != 1 {
		t.Fatalf("hook ran %d times, want a deadline bucket not rerun", runs)
	}
}

func TestStartKeepsTheLastOutcomeUntilACycleFinishesOK(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	var during cursor
	var readErr error
	hook := Hook{Name: "wait", Run: func(ctx context.Context, c Cycle) error {
		if c.Bucket == k {
			<-ctx.Done() // runs past the deadline
			return ctx.Err()
		}
		readErr = d.QueryRow(`SELECT finished_at IS NOT NULL, COALESCE(outcome, '') FROM cycle_cursor WHERE granularity = 'M5'`).
			Scan(&during.finished, &during.outcome)
		return nil
	}}
	r, _ := newRunner(d, hook)
	r.deadline = 20 * time.Millisecond

	mustTick(t, r, ctx, tick(k))
	r.deadline = time.Minute
	mustTick(t, r, ctx, tick(k+1))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if during.finished || during.outcome != "deadline" {
		t.Fatalf("cursor during the next cycle %+v, want unfinished with outcome deadline", during)
	}
	if c := readCursor(t, d, "M5"); c.bucket != k+1 || !c.finished || c.outcome != "ok" {
		t.Fatalf("cursor %+v, want bucket k+1 finished ok", c)
	}
}

func TestFailingHookDoesNotStopTheOthers(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	rec := &recorder{}
	fail := Hook{Name: "fail", Run: func(context.Context, Cycle) error { return errors.New("boom") }}
	crash := Hook{Name: "crash", Run: func(context.Context, Cycle) error { panic("boom") }}
	r, _ := newRunner(d, fail, crash, rec.hook())

	mustTick(t, r, ctx, tick(k))
	if got := rec.buckets(); !slices.Equal(got, []int64{k}) {
		t.Fatalf("third hook saw %v, want [k]", got)
	}
	if c := readCursor(t, d, "M5"); !c.finished || c.outcome != "hook_error" || c.detail != "fail,crash" {
		t.Fatalf("cursor %+v, want hook_error naming fail,crash", c)
	}
	mustTick(t, r, ctx, tick(k).Add(time.Minute))
	if got := rec.buckets(); len(got) != 1 {
		t.Fatalf("buckets %v, want a hook_error bucket not rerun", got)
	}
}

// watch stores a watcher list, which sets the granularities the runner cycles.
func watch(t *testing.T, d *sql.DB, watchers string) {
	t.Helper()
	if _, _, err := settings.Write(context.Background(), d, settings.FromAPI, map[string]any{"watchers": watchers}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBadCursorDoesNotStopTheOtherGranularities(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	watch(t, d, "A|M1,B|M5")
	seed(t, d, "M1", 1, Bucket(tick(k), 1), true)
	if _, err := d.Exec(`UPDATE cycle_cursor SET bucket = 'x' WHERE granularity = 'M1'`); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	r, log := newRunner(d, rec.hook())

	err := r.Tick(ctx, tick(k))
	r.Wait()
	if err == nil {
		t.Fatal("Tick returned no error for the M1 cursor")
	}
	if got := rec.buckets(); !slices.Equal(got, []int64{k}) {
		t.Fatalf("buckets %v, want the M5 bucket k", got)
	}
	if !strings.Contains(log.String(), "granularity=M1") {
		t.Fatalf("log %q does not name M1", log.String())
	}
}

func TestCoDueGranularitiesRunConcurrently(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	watch(t, d, "A|M1,B|M5")
	m1, m5 := make(chan struct{}), make(chan struct{})
	// Each granularity signals, then waits for the other: both pass only when both cycles are in flight at once.
	meet := Hook{Name: "meet", Run: func(_ context.Context, c Cycle) error {
		mine, other := m1, m5
		if c.Granularity == "M5" {
			mine, other = m5, m1
		}
		close(mine)
		select {
		case <-other:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("the other granularity never ran")
		}
	}}
	r, _ := newRunner(d, meet)

	mustTick(t, r, ctx, tick(k))
	for _, g := range []string{"M1", "M5"} {
		if c := readCursor(t, d, g); !c.finished || c.outcome != "ok" {
			t.Fatalf("%s cursor %+v, want finished ok", g, c)
		}
	}
}

func TestCrashedCycleRerunsItsBucketThenTheLaterOnes(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		now  time.Time
		want []int64
	}{
		{"in the crashed bucket", tick(k), []int64{k}},
		{"two buckets later", tick(k + 2), seq(k, k+2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := testutil.DB(t)
			seed(t, d, "M5", 5, k, false)
			rec := &recorder{}
			r, _ := newRunner(d, rec.hook())
			mustTick(t, r, ctx, c.now)
			mustTick(t, r, ctx, c.now.Add(time.Minute))
			if got := rec.buckets(); !slices.Equal(got, c.want) {
				t.Fatalf("buckets %v, want %v", got, c.want)
			}
			if cur := readCursor(t, d, "M5"); cur.bucket != c.want[len(c.want)-1] || !cur.finished || cur.outcome != "ok" {
				t.Fatalf("cursor %+v, want the last bucket finished ok", cur)
			}
		})
	}
}

func TestCancelledParentLeavesTheCycleUnfinished(t *testing.T) {
	d := testutil.DB(t)
	ctx, cancel := context.WithCancel(context.Background())
	rec := &recorder{}
	stop := Hook{Name: "stop", Run: func(context.Context, Cycle) error { cancel(); return nil }}
	r, _ := newRunner(d, stop, rec.hook())

	mustTick(t, r, ctx, tick(k))
	if got := rec.buckets(); len(got) != 0 {
		t.Fatalf("a hook ran after the parent context ended: %v", got)
	}
	if c := readCursor(t, d, "M5"); c.bucket != k || c.finished || c.outcome != "" {
		t.Fatalf("cursor %+v, want bucket k with no finish", c)
	}
	restarted, _ := newRunner(d, rec.hook())
	mustTick(t, restarted, context.Background(), tick(k+2))
	if got := rec.buckets(); !slices.Equal(got, seq(k, k+2)) {
		t.Fatalf("buckets after cancellation %v, want k through k+2", got)
	}
}

func TestFirstRunAndCadenceChangeWaitForAnInPhaseMinute(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		seed bool
	}{{"no cursor", false}, {"cursor of a 1 minute cadence", true}} {
		t.Run(c.name, func(t *testing.T) {
			d := testutil.DB(t)
			if c.seed {
				seed(t, d, "M5", 1, Bucket(tick(k), 1), true)
			}
			rec := &recorder{}
			r, _ := newRunner(d, rec.hook())
			mustTick(t, r, ctx, tick(k).Add(2*time.Minute)) // minute 3 of bucket k is off phase
			if got := rec.buckets(); len(got) != 0 {
				t.Fatalf("an off-phase tick ran %v", got)
			}
			mustTick(t, r, ctx, tick(k+1))
			if got := rec.buckets(); !slices.Equal(got, []int64{k + 1}) {
				t.Fatalf("buckets %v, want only the current bucket k+1", got)
			}
			if cur := readCursor(t, d, "M5"); cur.minutes != 5 || cur.bucket != k+1 || cur.outcome != "ok" {
				t.Fatalf("cursor %+v, want 5 minutes at bucket k+1 ok", cur)
			}
		})
	}
}
