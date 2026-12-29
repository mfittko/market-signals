package alert

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

const (
	flipID    = "A/USD|M5|2026-01-06T17:35:00Z|supertrend-flip"
	impulseID = "A/USD|M5|2026-01-06T17:35:00Z|volume-impulse"
	sentFlip  = "01-06T17:35 supertrend-flip buy 880.25 100 alert looks good 1"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// notifyJudge stands in for the filter. It decides the window's last flip with an alert or, when suppress is set, a
// suppress verdict. before runs first on each call, and its error is the judge's error. edit changes the decision.
type notifyJudge struct {
	suppress bool
	before   func(ctx context.Context, call int) error
	edit     func(*FlipDecision)
	mu       sync.Mutex
	calls    int
}

func (j *notifyJudge) judge(ctx context.Context, inst, gran string, closed []marketdata.Candle) (FlipDecision, error) {
	j.mu.Lock()
	j.calls++
	call := j.calls
	j.mu.Unlock()
	if j.before != nil {
		if err := j.before(ctx, call); err != nil {
			return FlipDecision{}, err
		}
	}
	bars := marketdata.IndicatorCandles(closed)
	st, err := indicator.Supertrend(bars, 10, 3)
	if err != nil {
		return FlipDecision{}, err
	}
	flips := indicator.Flips(bars, st)
	f := flips[len(flips)-1]
	at := closed[f.Index].Time
	verdict, reason := "alert", "looks good"
	if j.suppress {
		verdict = "suppress"
	}
	d := FlipDecision{
		Row: Signal{Instrument: inst, Granularity: gran, Time: at, Kind: "supertrend-flip", Signal: f.Signal, Price: &f.Price,
			WinRate: indicator.WinRate(flips), Verdict: &verdict, Reason: &reason},
		Snapshot: &FlipSnapshot{Snapshot: indicator.AxisSnapshot(bars[:f.Index+1], inst, gran, f.Signal), Verdict: verdict},
	}
	if !j.suppress {
		d.Row.Notified = 1
		d.Event = &Event{Kind: "supertrend-flip", Instrument: inst, Timeframe: gran, BarTime: at, Message: inst + " flip",
			DeepLink: DeepLink("", inst, gran, at, "supertrend-flip")}
	}
	if j.edit != nil {
		j.edit(&d)
	}
	return d, nil
}

func (j *notifyJudge) count() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.calls
}

func notifyHook(d *sql.DB, log *slog.Logger, j *notifyJudge) scheduler.Hook {
	return FlipHook(d, log, &Notify{Judge: j.judge, Location: time.UTC})
}

// runNotify runs the notify-on hook for the M5 cycle that starts when bar i closes.
func runNotify(ctx context.Context, d *sql.DB, log *slog.Logger, j *notifyJudge, i int) error {
	start := m5(i + 1)
	return notifyHook(d, log, j).Run(ctx, scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5),
		Start: start, End: start.Add(5 * time.Minute)})
}

// notifyStore holds the buy flip series of A/USD through bar 499, with Go owning alerts and Pushover on.
func notifyStore(t *testing.T) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5"})
	enablePushover(t, d, true)
	storeSeries(t, d, "A/USD", 0, 499, 499)
	return d
}

func mustExec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// spike gives bars i-1 and i of A/USD ten times the volume and rising bodies: a buy impulse that closes at bar i.
func spike(t *testing.T, d *sql.DB, i int) {
	t.Helper()
	mustExec(t, d, `UPDATE candles SET volume = 10, close = open + 0.125 WHERE instrument = 'A/USD' AND time = ?`, db.TS(m5(i-1)))
	mustExec(t, d, `UPDATE candles SET volume = 10, close = max(close, open + 0.125) WHERE instrument = 'A/USD' AND time = ?`, db.TS(m5(i)))
}

// query lists the rows of q, each as its columns joined by spaces.
func query(t *testing.T, d *sql.DB, q string) []string {
	t.Helper()
	rows, err := d.Query(q)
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
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(fmt.Sprintln(vals...), "\n"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func outbox(t *testing.T, d *sql.DB) []string {
	return query(t, d, `SELECT alert_id, adapter, status, attempts FROM alert_deliveries ORDER BY alert_id, adapter`)
}

func snapshots(t *testing.T, d *sql.DB) []string {
	return query(t, d, `SELECT instrument, time, schema_version, json_extract(snapshot, '$.flip'), filter_verdict, context IS NULL
		FROM signal_snapshots ORDER BY instrument, time`)
}

const flipSnapshot = "A/USD 2026-01-06 17:35:00 +0000 UTC 1 buy alert 1"

func TestNotifyCommitsTheFlipSnapshotAndDeliveriesTogether(t *testing.T) {
	for _, c := range []struct {
		name   string
		on     any
		outbox []string
	}{
		{"pushover on", true, []string{flipID + " pushover pending 0"}},
		{"pushover off", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := notifyStore(t)
			enablePushover(t, d, c.on)
			if err := runNotify(t.Context(), d, discard, &notifyJudge{}, 499); err != nil {
				t.Fatal(err)
			}
			wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
			wantRows(t, snapshots(t, d), flipSnapshot)
			wantRows(t, outbox(t, d), c.outbox...)
		})
	}
}

// The impulse row is written after the flip's Enqueue, so its abort must roll the enqueued delivery back too.
func TestNotifyRollsBackAnEnqueueWhenALaterWriteFailsAndReplaysIt(t *testing.T) {
	d := notifyStore(t)
	spike(t, d, 499)
	mustExec(t, d, `CREATE TRIGGER fail_impulse BEFORE INSERT ON signals WHEN NEW.kind = 'volume-impulse'
		BEGIN SELECT RAISE(ABORT, 'impulse failed'); END`)
	j := &notifyJudge{}
	if err := runNotify(t.Context(), d, discard, j, 499); err == nil || !strings.Contains(err.Error(), "impulse failed") {
		t.Fatalf("impulse failure: %v", err)
	}
	wantRows(t, flipRows(t, d, "A/USD"))
	wantRows(t, snapshots(t, d))
	wantRows(t, outbox(t, d))
	mustExec(t, d, `DROP TRIGGER fail_impulse`)
	for range 2 { // the replay, then a rerun that finds the row
		if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
			t.Fatal(err)
		}
	}
	wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 volume-impulse buy 880.25 null null flip alert already sent 0", sentFlip)
	wantRows(t, snapshots(t, d), flipSnapshot)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	if n := j.count(); n != 2 {
		t.Fatalf("judge calls %d, want 2", n)
	}
}

func TestNotifyHoldsNoRowOrWriteLockWhileTheJudgeRuns(t *testing.T) {
	d := notifyStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	j := &notifyJudge{before: func(context.Context, int) error { close(entered); <-release; return nil }}
	done := make(chan error, 1)
	go func() { done <- runNotify(context.Background(), d, discard, j, 499) }()
	<-entered
	wantRows(t, flipRows(t, d, "A/USD"))
	wantRows(t, outbox(t, d))
	wrote := make(chan error, 1)
	go func() {
		wrote <- db.Write(context.Background(), d, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE candles SET volume = volume WHERE instrument = 'none'`)
			return err
		})
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("a write waited for the judge")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
}

func TestNotifySuppressedFlipSendsNothingAndLeavesTheImpulse(t *testing.T) {
	d := notifyStore(t)
	spike(t, d, 499)
	if err := runNotify(t.Context(), d, discard, &notifyJudge{suppress: true}, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"),
		"01-06T17:35 volume-impulse buy 880.25 null alert volume impulse 1",
		"01-06T17:35 supertrend-flip buy 880.25 100 suppress looks good 0")
	wantRows(t, snapshots(t, d), "A/USD 2026-01-06 17:35:00 +0000 UTC 1 buy suppress 1")
	wantRows(t, outbox(t, d), impulseID+" pushover pending 0")
}

func TestNotifySentFlipFoldsTheImpulseOfItsBar(t *testing.T) {
	d := notifyStore(t)
	spike(t, d, 499)
	if err := runNotify(t.Context(), d, discard, &notifyJudge{}, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"),
		"01-06T17:35 volume-impulse buy 880.25 null null flip alert already sent 0", sentFlip)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
}

// The adapter runs the next cycle during its first send. The cycle finishes while the send hangs or fails, and the
// delivery ends failed after 3 attempts with the signal row unchanged.
func TestNotifyCycleRunsWhileAnAdapterHangsOrFails(t *testing.T) {
	for _, hang := range []bool{false, true} {
		t.Run(map[bool]string{false: "failing", true: "hanging"}[hang], func(t *testing.T) {
			d := notifyStore(t)
			j := &notifyJudge{}
			if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
				t.Fatal(err)
			}
			// The series is far older than 3 bars at the wall clock, so make the row due at the bar close instead.
			mustExec(t, d, `UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(m5(500)))
			storeSeries(t, d, "A/USD", 500, 500, 499)
			clk := &clock{t: m5(500).Add(time.Minute)}
			cycled := make(chan error, 1)
			a := &fakeAdapter{clk: clk, fail: 3, meet: func() { cycled <- runNotify(context.Background(), d, discard, j, 500) }}
			disp := &Dispatcher{DB: d, Adapters: []Adapter{a}, Log: discard, Now: clk.now}
			if hang {
				a.block = make(chan struct{})
				defer close(a.block)
				disp.Timeout = 20 * time.Millisecond
			}
			for _, wait := range []time.Duration{0, 10 * time.Second, 20 * time.Second} {
				clk.add(wait)
				if err := disp.Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-cycled; err != nil {
				t.Fatal(err)
			}
			if got := row(t, d, flipID, PushoverName); got.status != "failed" || got.attempts != 3 {
				t.Fatalf("delivery %+v", got)
			}
			wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
			if n := j.count(); n != 1 {
				t.Fatalf("judge calls %d, want 1", n)
			}
		})
	}
}

func TestNotifyDropsADecisionThatNoLongerMatchesTheFlip(t *testing.T) {
	for _, c := range []struct {
		name   string
		before func(*sql.DB) func(context.Context, int) error
		edit   func(*FlipDecision)
		logged bool
	}{
		{name: "repair removes the flip", before: func(d *sql.DB) func(context.Context, int) error {
			return func(context.Context, int) error {
				_, err := d.Exec(`UPDATE candles SET open=875, high=875.125, low=874.625, close=874.75 WHERE time >= ?`, db.TS(m5(499)))
				return err
			}
		}},
		{name: "decision for another bar", edit: func(dec *FlipDecision) { dec.Row.Time = dec.Row.Time.Add(-5 * time.Minute) }, logged: true},
		{name: "decision for another direction", edit: func(dec *FlipDecision) { dec.Row.Signal = "sell" }, logged: true},
		{name: "event for another instrument", edit: func(dec *FlipDecision) { dec.Event.Instrument = "B/USD" }, logged: true},
		{name: "event for another timeframe", edit: func(dec *FlipDecision) { dec.Event.Timeframe = "H1" }, logged: true},
		{name: "event for another kind", edit: func(dec *FlipDecision) { dec.Event.Kind = "volume-impulse" }, logged: true},
		{name: "event for another bar", edit: func(dec *FlipDecision) { dec.Event.BarTime = dec.Event.BarTime.Add(-5 * time.Minute) }, logged: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := notifyStore(t)
			j := &notifyJudge{edit: c.edit}
			if c.before != nil {
				j.before = c.before(d)
			}
			var logs strings.Builder
			if err := runNotify(t.Context(), d, slog.New(slog.NewTextHandler(&logs, nil)), j, 499); err != nil {
				t.Fatal(err)
			}
			wantRows(t, flipRows(t, d, "A/USD"))
			wantRows(t, snapshots(t, d))
			wantRows(t, outbox(t, d))
			if strings.Contains(logs.String(), "drops a decision") != c.logged {
				t.Fatalf("logs %q", logs.String())
			}
			// A mismatch rolls back the first commit pass and drops only after the second judge call.
			if want := map[bool]int{false: 1, true: 2}[c.logged]; j.count() != want {
				t.Fatalf("judge calls %d, want %d", j.count(), want)
			}
		})
	}
}

// The stored notified follows the event, whatever the judge's row says.
func TestNotifyStoresNotifiedFromTheEvent(t *testing.T) {
	for _, c := range []struct {
		name     string
		suppress bool
		notified int
		row      string
		outbox   []string
	}{
		{"no event with notified 1", true, 1, "01-06T17:35 supertrend-flip buy 880.25 100 suppress looks good 0", nil},
		{"event with notified 0", false, 0, sentFlip, []string{flipID + " pushover pending 0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := notifyStore(t)
			j := &notifyJudge{suppress: c.suppress, edit: func(dec *FlipDecision) { dec.Row.Notified = c.notified }}
			if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
				t.Fatal(err)
			}
			wantRows(t, flipRows(t, d, "A/USD"), c.row)
			wantRows(t, outbox(t, d), c.outbox...)
		})
	}
}

// The last closed bar, with a volume spike, lands between the read pass and the commit pass. The commit pass rolls
// back, and the second pass judges the flip and commits it with the folded impulse of its bar: one push.
func TestNotifyJudgesAgainAFlipThatAppearsAfterTheReadPass(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5"})
	enablePushover(t, d, true)
	storeSeries(t, d, "A/USD", 0, 498, 499)
	var logs strings.Builder
	var once sync.Once
	log := slog.New(&onLog{Handler: slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}),
		msg: "flip hook skips a pair without its last closed bar", fn: func() {
			once.Do(func() { storeSeries(t, d, "A/USD", 499, 499, 499); spike(t, d, 499) })
		}})
	j := &notifyJudge{}
	if err := runNotify(t.Context(), d, log, j, 499); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "judges a flip again") || strings.Contains(logs.String(), "drops a decision") {
		t.Fatalf("logs %q", logs.String())
	}
	history := []string{"01-06T17:35 volume-impulse buy 880.25 null null flip alert already sent 0", sentFlip}
	wantRows(t, flipRows(t, d, "A/USD"), history...)
	wantRows(t, snapshots(t, d), flipSnapshot)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	if n := j.count(); n != 1 {
		t.Fatalf("judge calls %d, want 1", n)
	}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), history...)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	if n := j.count(); n != 1 {
		t.Fatalf("judge calls %d, want 1", n)
	}
}

// onLog runs fn when a record with message msg is handled.
type onLog struct {
	slog.Handler
	msg string
	fn  func()
}

func (h *onLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.fn()
	}
	return h.Handler.Handle(ctx, r)
}

func TestFlipHookRefusesANotifyWithoutJudgeOrLocation(t *testing.T) {
	d := notifyStore(t)
	j := &notifyJudge{}
	for _, n := range []*Notify{{Location: time.UTC}, {Judge: j.judge}} {
		start := m5(500)
		err := FlipHook(d, discard, n).Run(t.Context(), scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute)})
		if err == nil || err.Error() != "flip hook notify needs a judge and a location" {
			t.Fatalf("notify %+v: %v", n, err)
		}
	}
	wantRows(t, flipRows(t, d, "A/USD"))
	if n := j.count(); n != 0 {
		t.Fatalf("judge calls %d, want 0", n)
	}
}

// The new owner sends the flip while it is fresh, so a decision judged before the switch writes nothing.
func TestNotifyDropsTheDecisionWhenOwnershipChangesDuringTheJudge(t *testing.T) {
	d := notifyStore(t)
	spike(t, d, 499)
	j := &notifyJudge{before: func(context.Context, int) error {
		_, err := d.Exec(`UPDATE settings SET value = '"node"' WHERE key = 'jobOwner.alerts'`)
		return err
	}}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"))
	wantRows(t, snapshots(t, d))
	wantRows(t, outbox(t, d))
}

func TestNotifyReturnsAJudgeErrorAndRetriesTheFlip(t *testing.T) {
	d := notifyStore(t)
	j := &notifyJudge{before: func(_ context.Context, call int) error {
		if call == 1 {
			return errors.New("judge broke")
		}
		return nil
	}}
	if err := runNotify(t.Context(), d, discard, j, 499); err == nil || err.Error() != "A/USD|M5: judge broke" {
		t.Fatalf("judge error: %v", err)
	}
	wantRows(t, flipRows(t, d, "A/USD"))
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
}

// cycleNow is a tick of the M5 cycle that starts when bar 499 closes, at its in-phase minute.
func cycleNow() time.Time { return m5(500).Add(110 * time.Second) }

// runCycle runs one runner tick at cycleNow and waits for its cycles.
func runCycle(t *testing.T, ctx context.Context, d *sql.DB, hooks ...scheduler.Hook) {
	t.Helper()
	r := &scheduler.Runner{DB: d, Hooks: hooks, Log: discard, Now: cycleNow}
	if err := r.Tick(ctx, cycleNow()); err != nil {
		t.Fatal(err)
	}
	r.Wait()
}

func cursor(t *testing.T, d *sql.DB) []string {
	return query(t, d, `SELECT granularity, bucket, finished_at IS NOT NULL, outcome FROM cycle_cursor`)
}

// A stop during the judge commits nothing, even when the model answers after it. The restart reruns the unfinished
// bucket and judges the flip once more.
func TestNotifyRerunsABucketThatStoppedDuringTheJudge(t *testing.T) {
	d := notifyStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	j := &notifyJudge{before: func(_ context.Context, call int) error {
		if call == 1 {
			cancel()
		}
		return nil
	}}
	runCycle(t, ctx, d, notifyHook(d, discard, j))
	wantRows(t, flipRows(t, d, "A/USD"))
	wantRows(t, outbox(t, d))
	bucket := scheduler.Bucket(m5(500), 5)
	wantRows(t, cursor(t, d), fmt.Sprintf("M5 %d 0 <nil>", bucket))

	d = restartStore(t, d)
	runCycle(t, t.Context(), d, notifyHook(d, discard, j))
	wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	wantRows(t, cursor(t, d), fmt.Sprintf("M5 %d 1 ok", bucket))
	if n := j.count(); n != 2 {
		t.Fatalf("judge calls %d, want 2", n)
	}
}

func TestNotifyRerunAfterACommitEnqueuesNothing(t *testing.T) {
	d := notifyStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	j := &notifyJudge{}
	stop := scheduler.Hook{Name: "stop", Run: func(context.Context, scheduler.Cycle) error { cancel(); return nil }}
	runCycle(t, ctx, d, notifyHook(d, discard, j), stop)
	wantRows(t, cursor(t, d), fmt.Sprintf("M5 %d 0 <nil>", scheduler.Bucket(m5(500), 5)))

	d = restartStore(t, d)
	runCycle(t, t.Context(), d, notifyHook(d, discard, j))
	wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
	wantRows(t, snapshots(t, d), flipSnapshot)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	if n := j.count(); n != 1 {
		t.Fatalf("judge calls %d, want 1", n)
	}
}

func TestNotifySameHeadRebuildKeepsTheCommit(t *testing.T) {
	d := notifyStore(t)
	j := &notifyJudge{}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	d = restartStore(t, d)
	if err := db.MigrateSQLite(t.Context(), d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), sentFlip)
	wantRows(t, snapshots(t, d), flipSnapshot)
	wantRows(t, outbox(t, d), flipID+" pushover pending 0")
	if n := j.count(); n != 1 {
		t.Fatalf("judge calls %d, want 1", n)
	}
}

// Later steps see the committed flip as processed. The dispatcher sends the pending row once and never again, the
// impulse cooldown holds through its inclusive boundary, a re-detection stays a duplicate and recheck rows stay.
func TestNotifyLaterStepsKeepCommittedHistory(t *testing.T) {
	d := notifyStore(t)
	setFlipSettings(t, d, map[string]any{"watchers": "A/USD|M5,NEAR/USD|M5"})
	storeSeries(t, d, "NEAR/USD", 0, 499, 499)
	mustExec(t, d, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('NEAR/USD', 'M5', ?, 'supertrend-flip', 'buy', 1)`,
		db.TS(m5(496)))
	spike(t, d, 499)
	j := &notifyJudge{}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `INSERT INTO rechecks (source_key, instrument, granularity, signal_time, at, verdict, reason)
		VALUES ('go:1', 'A/USD', 'M5', ?, ?, 'hold', 'still valid')`, db.TS(m5(499)), db.TS(m5(500)))
	rechecks := `SELECT * FROM rechecks`
	before := query(t, d, rechecks)
	near := []string{
		"01-06T17:35 supertrend-flip buy 880.25 100 duplicate re-detection of 2026-01-06T17:20:00.000000000Z 0",
		"01-06T17:20 supertrend-flip buy 1 null null null 0",
	}
	history := []string{"01-06T17:35 volume-impulse buy 880.25 null null flip alert already sent 0", sentFlip}

	// The next step sees the flip one bar old. The dispatcher then sends the pending row once.
	storeSeries(t, d, "A/USD", 500, 500, 499)
	storeSeries(t, d, "NEAR/USD", 500, 500, 499)
	mustExec(t, d, `UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(m5(500)))
	clk := &clock{t: m5(501)}
	a := &fakeAdapter{clk: clk}
	disp := &Dispatcher{DB: d, Adapters: []Adapter{a}, Log: discard, Now: clk.now}
	for range 2 {
		if err := runNotify(t.Context(), d, discard, j, 500); err != nil {
			t.Fatal(err)
		}
		if err := disp.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, ids := a.sent(); fmt.Sprint(ids) != "["+flipID+"]" {
		t.Fatalf("sent %q", ids)
	}
	wantRows(t, outbox(t, d), flipID+" pushover sent 1")

	// Ten bars after the impulse, a second spike is inside the inclusive cooldown; one bar later it is outside.
	storeSeries(t, d, "A/USD", 501, 510, 499)
	spike(t, d, 509)
	if err := runNotify(t.Context(), d, discard, j, 509); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), history...)
	mustExec(t, d, `UPDATE candles SET volume = 1 WHERE instrument = 'A/USD' AND time = ?`, db.TS(m5(508)))
	spike(t, d, 510)
	if err := runNotify(t.Context(), d, discard, j, 510); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD")[:1], "01-06T18:30 volume-impulse buy 877.875 null alert volume impulse 1")
	wantRows(t, flipRows(t, d, "A/USD")[1:], history...)
	wantRows(t, flipRows(t, d, "NEAR/USD"), near...)
	wantRows(t, query(t, d, rechecks), before...)
	if n := j.count(); n != 1 {
		t.Fatalf("judge calls %d, want 1", n)
	}
}
