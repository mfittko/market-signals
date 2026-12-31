package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var noon = time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)

func configure(t *testing.T, d *sql.DB, values map[string]any) {
	t.Helper()
	_, _, err := settings.Write(t.Context(), d, settings.FromAPI, values, nil)
	check(t, err)
}

func m1Cycle(start time.Time) scheduler.Cycle {
	return scheduler.Cycle{Granularity: "M1", Minutes: 1, Start: start, End: start.Add(time.Minute), At: start.Add(50 * time.Second)}
}

func runHook(t *testing.T, d *sql.DB, start time.Time) {
	t.Helper()
	check(t, Hook(d).Run(t.Context(), m1Cycle(start)))
}

// runHooks runs every M1 cycle that starts after from and at or before to.
func runHooks(t *testing.T, d *sql.DB, from, to time.Time) {
	t.Helper()
	for at := from.Add(time.Minute); !at.After(to); at = at.Add(time.Minute) {
		runHook(t, d, at)
	}
}

// storeWTI stores the whole fixture at once, so a cycle that reads past its start changes a result.
func storeWTI(t *testing.T, d *sql.DB) {
	t.Helper()
	var cs []marketdata.Candle
	for _, b := range wtiBars(t) {
		cs = append(cs, marketdata.Candle{Time: barTime(t, b.Time), Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume, Complete: true})
	}
	_, err := marketdata.Upsert(t.Context(), d, wti, "M1", cs)
	check(t, err)
	for _, s := range wtiSignals(t) {
		storeSignal(t, d, s)
	}
}

func liveWTI(t *testing.T, d *sql.DB) {
	t.Helper()
	storeWTI(t, d)
	configure(t, d, map[string]any{"watchers": wti + "|M1," + wti + "|M5", "PUSHOVER_ENABLED": true})
}

// queued returns the event of each delivery row by alert id.
func queued(t *testing.T, d *sql.DB) map[string]alert.Event {
	t.Helper()
	rows, err := d.Query(`SELECT alert_id, event FROM alert_deliveries`)
	check(t, err)
	defer rows.Close()
	out := map[string]alert.Event{}
	for rows.Next() {
		var id, body string
		var ev alert.Event
		check(t, rows.Scan(&id, &body))
		check(t, json.Unmarshal([]byte(body), &ev))
		out[id] = ev
	}
	check(t, rows.Err())
	return out
}

func count(t *testing.T, d *sql.DB, from string, args ...any) int {
	t.Helper()
	var n int
	check(t, d.QueryRow("SELECT count(*) FROM "+from, args...).Scan(&n))
	return n
}

const reversalID = wti + "|M1|2026-10-01T06:08:00Z|watch-1"

func TestHookFollowsStoredBarsLikeTheReplay(t *testing.T) {
	replay := testutil.DB(t)
	configure(t, replay, map[string]any{"PUSHOVER_ENABLED": true}) // the watches name the delivery of each event
	replayWTI(t, replay, wtiBars(t), wtiSignals(t), windowStart, windowEnd)
	wantWs, wantAudits := stored(t, replay)

	d := testutil.DB(t)
	liveWTI(t, d)
	runHooks(t, d, windowStart, clock(5, 40))
	if ws, audits := stored(t, d); len(ws) != 1 || ws[0].OpenedAt != db.TS(clock(5, 40)) || len(audits[0]) != 0 {
		t.Fatalf("at the opening: %+v %+v", ws, audits)
	}
	runHook(t, d, clock(5, 41))
	if _, audits := stored(t, d); len(audits[0]) != 1 {
		t.Fatalf("after the next bar: %+v", audits)
	}
	runHooks(t, d, clock(5, 41), clock(6, 2))
	_, audits := stored(t, d)
	if last := audits[0][len(audits[0])-1]; last.Inputs.Judged != (Alert{"M1", clock(6, 1), "supertrend-flip", "sell"}) {
		t.Fatalf("the bar of the sent counter flip judges %+v", last.Inputs.Judged)
	}
	runHooks(t, d, clock(6, 2), windowEnd)
	if ws, audits := stored(t, d); !reflect.DeepEqual(ws, wantWs) || !reflect.DeepEqual(audits, wantAudits) {
		t.Fatalf("hook:\n%+v\n%+v\nreplay:\n%+v\n%+v", ws, audits, wantWs, wantAudits)
	}
}

// opened lists each watch as its instrument, opening time and triggers.
func opened(t *testing.T, d *sql.DB) []string {
	t.Helper()
	ws, err := List(t.Context(), d)
	check(t, err)
	out := []string{}
	for _, w := range ws {
		s := w.Instrument + " " + w.OpenedAt[11:16]
		for _, tr := range w.Triggers {
			s += " " + tr.Granularity + "@" + tr.BarTime[11:16]
		}
		out = append(out, s)
	}
	return out
}

func storeImpulse(t *testing.T, d *sql.DB, inst, gran string, age time.Duration) {
	t.Helper()
	storeSignal(t, d, alert.Signal{Instrument: inst, Granularity: gran, Kind: "volume-impulse", Signal: "buy", Time: noon.Add(-age)})
}

func TestHookOpensWatchesOnlyFromCurrentImpulsesOfFollowedInstruments(t *testing.T) {
	d := testutil.DB(t)
	watchers := []string{"PLAIN/USD|M5"}
	for _, inst := range []string{"FOLD/USD", "LIMIT/USD", "LIMIT5/USD", "MUTED/USD", "NEXT/USD", "ODD/USD", "OLD/USD", "OLD5/USD", "ORDER/USD"} {
		watchers = append(watchers, inst+"|M1")
	}
	configure(t, d, map[string]any{"watchers": strings.Join(watchers, ",")})
	for _, s := range []struct {
		inst, gran string
		minutes    int // the age of the bar open at noon
	}{
		{"FOLD/USD", "M5", 5}, {"MUTED/USD", "M1", 1},
		{"LIMIT/USD", "M1", 3}, {"LIMIT5/USD", "M5", 15}, {"OLD/USD", "M1", 4}, {"OLD5/USD", "M5", 20},
		{"NEXT/USD", "M5", 4}, {"PLAIN/USD", "M5", 5}, {"ODD/USD", "D", 1},
		{"ORDER/USD", "M5", 5}, {"ORDER/USD", "M1", 1}, {"ORDER/USD", "M1", 3},
	} {
		storeImpulse(t, d, s.inst, s.gran, time.Duration(s.minutes)*time.Minute)
	}
	_, err := d.Exec(`UPDATE signals SET reason = 'impulse alert already sent on M1' WHERE instrument = 'FOLD/USD';
		UPDATE signals SET verdict = 'muted', reason = 'thin hour' WHERE instrument = 'MUTED/USD'`)
	check(t, err)
	want := []string{"FOLD/USD 12:00 M5@11:55", "LIMIT/USD 12:00 M1@11:57", "LIMIT5/USD 12:00 M5@11:45", "MUTED/USD 12:00 M1@11:59",
		"ORDER/USD 12:00 M1@11:57 M1@11:59 M5@11:55"}
	for range 2 {
		runHook(t, d, noon)
		if got := opened(t, d); !slices.Equal(got, want) || count(t, d, "watch_triggers") != 7 {
			t.Fatalf("watches:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestHookTakesAnM5ImpulseThatIsStoredAfterTheM1Cycle(t *testing.T) {
	d := testutil.DB(t)
	configure(t, d, map[string]any{"watchers": "A/USD|M1,B/USD|M1"})
	runHook(t, d, noon)
	storeImpulse(t, d, "A/USD", "M5", 5*time.Minute)
	m5 := m1Cycle(noon)
	m5.Granularity = "M5"
	check(t, Hook(d).Run(t.Context(), m5))
	if got := opened(t, d); len(got) != 0 {
		t.Fatalf("the M5 cycle opened %q", got)
	}
	runHook(t, d, noon.Add(time.Minute))
	if got := opened(t, d); !slices.Equal(got, []string{"A/USD 12:01 M5@11:55"}) {
		t.Fatalf("watches %q", got)
	}
	// An active watch is still ticked when its pair leaves the watchers, and a new impulse does not join it.
	configure(t, d, map[string]any{"watchers": "B/USD|M1"})
	storeImpulse(t, d, "A/USD", "M1", -time.Minute)
	runHook(t, d, noon.Add(2*time.Minute))
	ws, err := List(t.Context(), d)
	check(t, err)
	if len(ws) != 1 || ws[0].State != "waiting for data" || len(ws[0].Triggers) != 1 {
		t.Fatalf("after the pair left: %+v", ws)
	}
}

func TestHookWritesNoModelOrLedgerRow(t *testing.T) {
	d := testutil.DB(t)
	liveWTI(t, d)
	configure(t, d, map[string]any{"noTradeGateEnabled": false})
	runHooks(t, d, clock(5, 39), clock(5, 45))
	if a, q := count(t, d, "watch_audit"), len(queued(t, d)); a != 5 || q != 2 {
		t.Fatalf("%d decisions, %d messages", a, q)
	}
	if n := count(t, d, "(SELECT 1 FROM model_spend UNION ALL SELECT 1 FROM ledger_journal)"); n != 0 {
		t.Fatalf("%d model or ledger rows", n)
	}
}

func TestHookEndsAWatchAfterAStopPastItsHardDeadline(t *testing.T) {
	for name, tc := range map[string]struct {
		bars      int // M1 bars from 11 hours before the opening on
		outcome   string
		decisions int
	}{
		"no bar since the opening": {11 * 60, "lifetime", 0},
		"stored missing bars":      {31 * 60, "unconfirmed", 30},
	} {
		t.Run(name, func(t *testing.T) {
			d := testutil.DB(t)
			configure(t, d, map[string]any{"watchers": "A/USD|M1", "PUSHOVER_ENABLED": true})
			var cs []marketdata.Candle
			for i := range tc.bars {
				cs = append(cs, marketdata.Candle{Time: noon.Add(time.Duration(i-11*60) * time.Minute), Open: 100, High: 102, Low: 99, Close: 101, Volume: 10, Complete: true})
			}
			_, err := marketdata.Upsert(t.Context(), d, "A/USD", "M1", cs)
			check(t, err)
			storeImpulse(t, d, "A/USD", "M1", time.Minute)
			runHook(t, d, noon)
			runHook(t, d, noon.Add(20*time.Hour)) // the newest 740 bars all close after the hard deadline
			ws, audits := stored(t, d)
			if len(ws) != 1 || ws[0].State != "discarded" || ws[0].Outcome != tc.outcome || len(audits[0]) != tc.decisions || len(queued(t, d)) != 0 {
				t.Fatalf("%+v, %d decisions, %d messages", ws, len(audits[0]), len(queued(t, d)))
			}
		})
	}
}

func TestHookEndsAWatchBeforeAnImpulseOfTheSameBarOpensTheNext(t *testing.T) {
	d := testutil.DB(t)
	configure(t, d, map[string]any{"watchers": "A/USD|M1"})
	storeImpulse(t, d, "A/USD", "M1", time.Minute)
	runHook(t, d, noon)
	storeImpulse(t, d, "A/USD", "M1", time.Minute-4*time.Hour) // its bar closes at the hard deadline of the watch
	runHook(t, d, noon.Add(4*time.Hour))
	if got := opened(t, d); !slices.Equal(got, []string{"A/USD 12:00 M1@11:59", "A/USD 16:00 M1@15:59"}) {
		t.Fatalf("watches %q", got)
	}
	if ws, _ := stored(t, d); ws[0].Outcome != "lifetime" || ws[1].State != "open" {
		t.Fatalf("watches %+v", ws)
	}
}

func TestDecisionAndMessageCommitTogetherAndOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watch.db")
	d := reopen(t, path)
	liveWTI(t, d)
	runHooks(t, d, windowStart, clock(6, 8))
	rows := func(want int) {
		t.Helper()
		if a, q := count(t, d, "watch_audit WHERE bar_time = ?", db.TS(clock(6, 8))), slices.Collect(maps.Keys(queued(t, d))); a != want || len(q) != want ||
			(want == 1 && q[0] != reversalID) {
			t.Fatalf("%d decisions, messages %q, want %d", a, q, want)
		}
	}
	_, err := d.Exec(`CREATE TRIGGER boom BEFORE UPDATE ON watches BEGIN SELECT RAISE(ABORT, 'boom'); END`) // Tick updates the watch last
	check(t, err)
	if err := Hook(d).Run(t.Context(), m1Cycle(clock(6, 9))); err == nil || !strings.Contains(err.Error(), wti+": ") {
		t.Fatalf("error %v", err)
	}
	rows(0)
	_, err = d.Exec(`DROP TRIGGER boom`)
	check(t, err)
	for range 2 {
		runHook(t, d, clock(6, 9))
		rows(1)
	}
	check(t, d.Close())
	d = reopen(t, path)
	runHook(t, d, clock(6, 9))
	rows(1)
}

type fakePushover struct{ sent []string }

func (*fakePushover) Name() string { return alert.PushoverName }
func (f *fakePushover) Send(_ context.Context, ev alert.Event) error {
	f.sent = append(f.sent, ev.ID())
	return nil
}

func TestLateDecisionIsStoredAndNotSent(t *testing.T) {
	whole := testutil.DB(t)
	liveWTI(t, whole)
	runHooks(t, whole, windowStart, clock(6, 9))
	_, want := stored(t, whole)
	late := testutil.DB(t)
	liveWTI(t, late)
	runHooks(t, late, windowStart, clock(5, 41))
	runHook(t, late, windowEnd)
	if _, got := stored(t, late); len(got) != 1 || !reflect.DeepEqual(got[0], want[0]) {
		t.Fatalf("after the gap:\n%+v\nwant:\n%+v", got, want)
	}
	for _, tc := range []struct {
		d           *sql.DB
		start       time.Time
		status, err string
		sent        []string
	}{
		{whole, clock(6, 9), "sent", "", []string{reversalID}},
		{late, windowEnd, "failed", "stale", nil},
	} {
		_, err := tc.d.Exec(`UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(tc.start)) // the insert took the wall clock
		check(t, err)
		push := &fakePushover{}
		check(t, (&alert.Dispatcher{DB: tc.d, Adapters: []alert.Adapter{push}, Log: slog.New(slog.DiscardHandler),
			Now: func() time.Time { return tc.start.Add(52 * time.Second) }}).Tick(t.Context()))
		rows, err := alert.Deliveries(t.Context(), tc.d, reversalID)
		check(t, err)
		if len(rows) != 1 || rows[0].Status != tc.status || rows[0].LastError != tc.err || !slices.Equal(push.sent, tc.sent) {
			t.Fatalf("cycle %s: %+v, sent %q", tc.start, rows, push.sent)
		}
	}
}

// The bars of a pause of two hours arrive together after it. The fixture ends within the pause, so flat bars follow it, and a
// fall in the first minute after the pause gives a current flip.
func TestAfterAPauseOnlyMessagesOfTheLastThreeBarsAreSent(t *testing.T) {
	d, log := testutil.DB(t), slog.New(slog.DiscardHandler)
	liveWTI(t, d)
	back := clock(7, 41)
	_, err := marketdata.Upsert(t.Context(), d, wti, "M1", barsAfterTheFixture(t, back))
	check(t, err)
	store := rules.Store{DB: d, Now: func() time.Time { return windowStart }}
	_, err = store.Create(t.Context(), domain.Rule{Version: 1, Instrument: wti, Timeframe: "M1", Mode: "repeat", ExpiresAt: windowStart.Add(24 * time.Hour),
		Conditions: []domain.Condition{{Kind: "close_beyond", Dir: "above", Level: 1}}}) // true on each bar
	check(t, err)
	runHooks(t, d, windowStart, clock(5, 41))

	runHook(t, d, back) // the follow-through still reads the stored flips of the fixture
	// The program stores no flip during a pause. A stored one would stop the flip hook before its check of the age.
	_, err = d.Exec(`DELETE FROM signals WHERE kind = 'supertrend-flip' AND time > ?`, db.TS(clock(5, 41)))
	check(t, err)
	judge := func(_ context.Context, inst, gran string, closed []marketdata.Candle) (alert.FlipDecision, error) {
		flips, _, err := alert.WindowFlips(closed, 1)
		if err != nil {
			return alert.FlipDecision{}, err
		}
		flip := flips[len(flips)-1]
		at := closed[flip.Index].Time
		return alert.FlipDecision{Row: alert.Signal{Time: at, Signal: flip.Signal}, Event: &alert.Event{Kind: "supertrend-flip", Instrument: inst, Timeframe: gran, BarTime: at}}, nil
	}
	start := back.Add(time.Minute)
	for _, at := range []time.Time{back, start} {
		for _, h := range []scheduler.Hook{alert.FlipHook(d, log, &alert.Notify{Judge: judge, Location: time.UTC}), rules.Hook(d), Hook(d)} {
			check(t, h.Run(t.Context(), m1Cycle(at)))
		}
	}
	_, err = d.Exec(`UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(start)) // the insert took the wall clock
	check(t, err)
	push, now := &fakePushover{}, start.Add(52*time.Second)
	check(t, (&alert.Dispatcher{DB: d, Adapters: []alert.Adapter{push}, Log: log, Now: func() time.Time { return now }}).Tick(t.Context()))
	late, ruled := false, false
	var flips []string
	for id, ev := range queued(t, d) {
		old := now.Sub(ev.BarTime) > 3*time.Minute
		late, ruled = late || id == reversalID && old, ruled || strings.Contains(id, "|rule-") && !old
		if ev.Kind == "supertrend-flip" {
			flips = append(flips, id)
		}
		if slices.Contains(push.sent, id) == old {
			t.Errorf("the message %s: sent %v, want %v", id, old, !old)
		}
	}
	if !late || !ruled {
		t.Errorf("the pause proves nothing: %v", queued(t, d))
	}
	if want := []string{wti + "|M1|2026-10-01T07:41:00Z|supertrend-flip"}; !slices.Equal(flips, want) {
		t.Errorf("messages of flips %q, want %q", flips, want)
	}
}

// barsAfterTheFixture are flat bars from the end of the fixture up to back, and then one bar that falls.
func barsAfterTheFixture(t *testing.T, back time.Time) (out []marketdata.Candle) {
	t.Helper()
	all := wtiBars(t)
	last := all[len(all)-1]
	for at := barTime(t, last.Time).Add(time.Minute); at.Before(back); at = at.Add(time.Minute) {
		out = append(out, marketdata.Candle{Time: at, Open: last.Close, High: last.Close, Low: last.Close, Close: last.Close, Volume: last.Volume, Complete: true})
	}
	return append(out, marketdata.Candle{Time: back, Open: last.Close, High: last.Close, Low: 90, Close: 90, Volume: last.Volume, Complete: true})
}

// The pause has a flip that is old after it, and the first bar after it is a new one.
func TestThePauseHasAnOldAndACurrentFlip(t *testing.T) {
	back := clock(7, 41)
	var cs []marketdata.Candle
	for _, b := range wtiBars(t) {
		cs = append(cs, marketdata.Candle{Time: barTime(t, b.Time), Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume, Complete: true})
	}
	cs = append(cs, barsAfterTheFixture(t, back)...)
	for name, tc := range map[string]struct {
		closed []marketdata.Candle
		fresh  bool
	}{"back": {cs[:len(cs)-1], false}, "a minute later": {cs, true}} {
		window := tc.closed[len(tc.closed)-marketdata.SignalWindow:]
		flips, fresh, err := alert.WindowFlips(window, 1)
		check(t, err)
		at := window[flips[len(flips)-1].Index].Time
		if fresh != tc.fresh || !at.After(clock(5, 41)) || fresh != at.Equal(back) {
			t.Errorf("%s: the newest flip is at %s, fresh %v", name, at, fresh)
		}
	}
}

func TestFailedMessageDoesNotStopTheWatch(t *testing.T) {
	d := testutil.DB(t)
	liveWTI(t, d)
	configure(t, d, map[string]any{"noTradeGateEnabled": false})
	runHooks(t, d, windowStart, clock(5, 41))
	_, err := d.Exec(`UPDATE alert_deliveries SET status = 'failed'`)
	check(t, err)
	if n := count(t, d, "alert_deliveries WHERE status = 'failed'"); n != 1 {
		t.Fatalf("%d failed messages", n)
	}
	runHooks(t, d, clock(5, 41), clock(5, 43))
	if a, q := count(t, d, "watch_audit"), count(t, d, "alert_deliveries WHERE status = 'pending'"); a != 3 || q != 1 {
		t.Fatalf("%d decisions, %d pending messages", a, q)
	}
}

func TestHookErrorDoesNotStopTheOtherImpulsesAndInstruments(t *testing.T) {
	d := testutil.DB(t)
	configure(t, d, map[string]any{"watchers": "A/USD|M1,B/USD|M1"})
	storeImpulse(t, d, "A/USD", "M1", time.Minute)
	storeImpulse(t, d, "B/USD", "M1", 2*time.Minute)
	storeImpulse(t, d, "B/USD", "M1", time.Minute)
	_, err := d.Exec(`CREATE TRIGGER boom BEFORE INSERT ON watch_triggers WHEN NEW.instrument = 'A/USD' BEGIN SELECT RAISE(ABORT, 'boom'); END;
		UPDATE signals SET signal = '' WHERE instrument = 'B/USD' AND time = '2026-01-05T11:58:00.000000Z'`)
	check(t, err)
	if err := Hook(d).Run(t.Context(), m1Cycle(noon)); err == nil || !strings.Contains(err.Error(), "A/USD: ") || !strings.Contains(err.Error(), "B/USD: ") {
		t.Fatalf("error %v", err)
	}
	if got := opened(t, d); !slices.Equal(got, []string{"B/USD 12:00 M1@11:59"}) {
		t.Fatalf("watches %q", got)
	}
}

func TestBlockedHookEndsAtItsLimitAndWritesNothing(t *testing.T) {
	d := testutil.DB(t)
	configure(t, d, map[string]any{"watchers": "A/USD|M1,B/USD|M1"})
	storeImpulse(t, d, "A/USD", "M1", time.Minute)
	storeImpulse(t, d, "B/USD", "M1", time.Minute)
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- db.Write(context.Background(), d, func(*sql.Tx) error { close(held); <-free; return nil })
	}()
	<-held
	err := hook(d, 100*time.Millisecond).Run(t.Context(), m1Cycle(noon))
	close(free)
	check(t, <-done)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %v", err)
	}
	runHook(t, d, noon.Add(time.Minute)) // the next cycle gets the lock
	if got := opened(t, d); !slices.Equal(got, []string{"A/USD 12:01 M1@11:59", "B/USD 12:01 M1@11:59"}) {
		t.Fatalf("watches %q", got)
	}
}
