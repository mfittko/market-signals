package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type fakeFeed struct {
	m      Market
	err    error
	refuse func(instrument string) error // per read; optional
}

func (f *fakeFeed) Market(_ context.Context, instrument, _ string) (Market, error) {
	if f.refuse != nil {
		if err := f.refuse(instrument); err != nil {
			return Market{}, err
		}
	}
	return f.m, f.err
}

type rig struct {
	t    *testing.T
	ctx  context.Context
	st   *queue.Store
	feed *fakeFeed
	svc  *Service
	base time.Time // the first minute after the entry
}

func newRig(t *testing.T, plan *domain.Plan) *rig {
	t.Helper()
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	openLong(t, st, "a1", "WTICO/USD", plan)
	// base follows the stored entry time, so a test that starts near a minute
	// boundary cannot put the first bar before the entry
	ps, err := st.ListPositions(ctx, "open", 1)
	if err != nil || len(ps) == 0 {
		t.Fatal("no open position", err)
	}
	f := &fakeFeed{}
	r := &rig{t: t, ctx: ctx, st: st, feed: f, base: ps[0].EntryTime.Truncate(time.Minute).Add(time.Minute)}
	r.svc = &Service{Store: st, Feed: f, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return r.base.Add(30 * time.Minute) }}
	return r
}

// openLong stores an agent and its accepted engine entry: long at 100, stop 98, target 106.
func openLong(t *testing.T, st *queue.Store, agent, instrument string, plan *domain.Plan) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertAgent(ctx, queue.Agent{ID: agent, Name: agent, Instrument: instrument, Granularity: "M5", Runtime: "mock",
		AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err := st.Ingest(ctx, queue.IngestInput{IdemKey: fmt.Sprintf("open-%d", time.Now().UnixNano()), Instrument: instrument, Granularity: "M5", Event: "flip",
		Source: "engine", Trigger: "flip", Payload: json.RawMessage(`{"close":100,"quote":{"last":100},"portfolio":{"halted":false,"positions":[]}}`)})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.Claim(ctx, "w", []string{"mock"})
	if err != nil || c == nil {
		t.Fatal("claim", err)
	}
	tgt := 106.0
	if _, err := st.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, queue.CompleteInput{Proposal: &domain.Decision{Action: "open", Side: "long", Notional: 1000, Stop: 98, Target: &tgt, Plan: plan}}); err != nil {
		t.Fatal(err)
	}
}

// bars appends bars starting n minutes after the base minute: o, h, l, c.
func (r *rig) bar(minute int, o, h, l, c float64) {
	r.feed.m.Bars = append(r.feed.m.Bars, Bar{Time: r.base.Add(time.Duration(minute) * time.Minute), Open: o, High: h, Low: l, Close: c, Volume: 10})
}

func (r *rig) tick() {
	r.t.Helper()
	if err := r.svc.Tick(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// tickNotJudged runs one tick that must report a position it could not judge.
func (r *rig) tickNotJudged() {
	r.t.Helper()
	if err := r.svc.Tick(r.ctx); !errors.Is(err, errNotJudged) {
		r.t.Fatalf("the tick returned %v, want %v", err, errNotJudged)
	}
}

func (r *rig) pos() queue.Position {
	r.t.Helper()
	ps, err := r.st.ListPositions(r.ctx, "", 5)
	if err != nil || len(ps) == 0 {
		r.t.Fatal("no position", err)
	}
	return ps[0]
}

func (r *rig) events() map[string]int {
	_, ev, err := r.st.GetPosition(r.ctx, r.pos().ID)
	if err != nil {
		r.t.Fatal(err)
	}
	k := map[string]int{}
	for _, e := range ev {
		k[e.Kind]++
	}
	return k
}

func (r *rig) wakeRuns() int {
	var n int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM runs r JOIN snapshots s ON s.id=r.snapshot_id WHERE s.source='monitor'`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestQuietBarsAdvanceOnceAndNeverRepeat(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	r.bar(0, 100, 100.5, 99.8, 100.2)
	r.bar(1, 100.2, 100.6, 99.9, 100.1)
	r.bar(2, 100.1, 100.4, 99.7, 100.3)
	r.tick()
	r.tick() // the same bars again must not count twice
	p := r.pos()
	if p.Status != "open" || p.BarsHeld != 3 || p.LastBarTime == nil || !p.LastBarTime.Equal(r.base.Add(2*time.Minute)) || p.LastClose != 100.3 {
		t.Fatalf("%+v", p)
	}
}

func TestBarsBeforeTheEntryAreIgnored(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	r.feed.m.Bars = append(r.feed.m.Bars, Bar{Time: r.base.Add(-10 * time.Minute), Open: 100, High: 100, Low: 50, Close: 60}) // would hit the stop
	r.bar(0, 100, 100.4, 99.6, 100)
	r.tick()
	if p := r.pos(); p.Status != "open" || p.BarsHeld != 1 {
		t.Fatalf("history before the entry must not act on the position: %+v", p)
	}
}

func TestStopFillClosesAtTheStopWithRealizedResult(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	r.bar(0, 100, 100.5, 99.5, 100)
	r.bar(1, 99, 99.2, 97.5, 98.5)
	r.tick()
	p := r.pos()
	if p.Status != "closed" || p.ExitReason != "stop" || p.ExitPrice == nil || *p.ExitPrice != 98 || *p.Realized != -20 {
		t.Fatalf("%+v", p)
	}
	r.feed.err = errors.New("engine down") // without an open position the pass stays clean whatever the feed says
	r.tick()
	if r.pos().BarsHeld != 1 {
		t.Fatal("a closed position is not advanced")
	}
}

func TestTrailedStopIsPersistedAndFillsLater(t *testing.T) {
	r := newRig(t, &domain.Plan{Trail: &domain.Trail{Kind: "atr", Mult: 2}})
	r.feed.m.ATR = 1
	r.bar(0, 100, 104.2, 100, 104)
	r.tick()
	if p := r.pos(); p.Stop != 102 || r.events()["trail"] != 1 {
		t.Fatalf("stop %v events %v", p.Stop, r.events())
	}
	r.bar(1, 103, 103.2, 101.5, 102.5) // touches the trailed stop, not the original one
	r.tick()
	if p := r.pos(); p.Status != "closed" || p.ExitReason != "stop" || *p.ExitPrice != 102 {
		t.Fatalf("%+v", p)
	}
}

func TestHaltedEngineClosesAtTheBarClose(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	r.feed.m.Halted = true
	r.bar(0, 100, 100.4, 99.6, 100.2)
	r.tick()
	if p := r.pos(); p.Status != "closed" || p.ExitReason != "kill_switch" || *p.ExitPrice != 100.2 {
		t.Fatalf("%+v", p)
	}
}

// A tick skips while the paper account is missing, and the next tick after the seed judges the
// stop, or closes at the bar close when the account is halted.
func TestTickJudgesThePositionWithTheGoAccount(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		halted       bool
		low, exit    float64
	}{
		{"healthy account fills the stop", "stop", false, 97, 98},
		{"halted account closes the position", "kill_switch", true, 99.8, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, &domain.Plan{})
			var logs strings.Builder
			r.svc.Log = slog.New(slog.NewTextHandler(&logs, nil))
			now := time.Now().UTC()
			r.svc.Feed = EngineFeed{DB: r.st.DB, Now: func() time.Time { return now }}
			end := now.Truncate(time.Minute)
			m1 := make([]marketdata.Candle, 30)
			for i := range m1 {
				m1[i] = marketdata.Candle{Time: end.Add(time.Duration(i-30) * time.Minute), Open: 100, High: 100.2, Low: 99.8, Close: 100, Volume: 10, Complete: true}
			}
			m1[29].Low = tc.low
			for g, cs := range map[string][]marketdata.Candle{"M1": m1, "M5": series(310, 5*time.Minute, now.Truncate(5*time.Minute))} {
				if _, err := marketdata.Upsert(r.ctx, r.st.DB, "WTICO/USD", g, cs); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.st.DB.Exec("UPDATE shadow_positions SET entry_time=?", db.TS(end.Add(-2*time.Minute))); err != nil {
				t.Fatal(err)
			}

			r.tickNotJudged()
			if p := r.pos(); p.Status != "open" || p.LastBarTime != nil || !strings.Contains(logs.String(), "paper account not seeded") {
				t.Fatalf("a missing account skips the tick and logs why: %+v %s", p, logs.String())
			}
			if err := ledger.Seed(r.ctx, r.st.DB, 1000, now); err != nil {
				t.Fatal(err)
			}
			if tc.halted {
				if err := ledger.Halt(r.ctx, r.st.DB, "stop", "test", now); err != nil {
					t.Fatal(err)
				}
			}
			r.tick()
			if p := r.pos(); p.Status != "closed" || p.ExitReason != tc.reason || p.ExitPrice == nil || *p.ExitPrice != tc.exit {
				t.Fatalf("want %s at %v: %+v %s", tc.reason, tc.exit, p, logs.String())
			}
		})
	}
}

// One position was open before the store got the choice, and a run in progress opens the other one after it.
func TestAgentPositionsGetTheirPricesAndTheirStopsWhileOandaIsOff(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	testutil.StoreSettings(t, r.st.DB, map[string]any{"watchers": "BCO/USD|M5", "oandaOff": true, "oandaHidden": []any{"WTICO/USD", "XAU/USD"}})
	openLong(t, r.st, "a2", "XAU/USD", &domain.Plan{})
	now := time.Now().UTC()
	if err := ledger.Seed(r.ctx, r.st.DB, 1000, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.DB.Exec("UPDATE shadow_positions SET entry_time=?", db.TS(now.Truncate(time.Minute).Add(-2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	asked := map[string]bool{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		asked[q.Get("instrument")+"|"+q.Get("granularity")] = true
		step, low := time.Minute, 97.0 // the stop is 98
		if q.Get("granularity") == "M5" {
			step, low = 5*time.Minute, 99
		}
		var rows []string
		for i := 310; i > 0; i-- {
			l := 99.0
			if i == 1 {
				l = low
			}
			rows = append(rows, fmt.Sprintf(`{"time":%q,"complete":true,"volume":10,"mid":{"o":"100","h":"101","l":"%v","c":"100"}}`,
				now.Truncate(step).Add(-time.Duration(i)*step).Format(marketdata.EngineTime), l))
		}
		fmt.Fprintf(w, `{"candles":[%s]}`, strings.Join(rows, ","))
	}))
	defer up.Close()
	k := &marketdata.Keeper{Store: marketdata.PGStore{DB: r.st.DB}, Feeds: marketdata.NewFeeds(r.st.DB, marketdata.Oanda{Client: up.Client(), CandlesURL: up.URL}),
		Log: slog.New(slog.DiscardHandler), Pause: time.Nanosecond}
	if err := k.Tick(r.ctx); err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"WTICO/USD|M1": true, "WTICO/USD|M5": true, "XAU/USD|M1": true, "XAU/USD|M5": true}; !maps.Equal(asked, want) {
		t.Errorf("the keeper asked for %v, want %v", asked, want)
	}
	r.svc.Feed = EngineFeed{DB: r.st.DB, Now: func() time.Time { return now }}
	r.tick()
	ps, err := r.st.ListPositions(r.ctx, "", 5)
	if err != nil || len(ps) != 2 {
		t.Fatal(ps, err)
	}
	for _, p := range ps {
		if p.Status != "closed" || p.ExitReason != "stop" || p.ExitPrice == nil || *p.ExitPrice != 98 {
			t.Errorf("%s: %+v", p.Instrument, p)
		}
	}
}

func TestFeedErrorLeavesThePositionUntouchedAndCatchesUpLater(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	r.bar(0, 100, 100.4, 99.6, 100.2)
	r.feed.err = errors.New("engine down")
	r.tickNotJudged()
	if r.pos().BarsHeld != 0 {
		t.Fatal("no bars may be applied while the feed is down")
	}
	r.feed.err = nil
	r.tick()
	if r.pos().BarsHeld != 1 {
		t.Fatal("the next tick catches up")
	}
}

// A hold-back is the normal wait for the keeper, so it logs at Debug; other feed errors stay at Warn. Neither kind of
// pass is clean, and Run adds no line of its own.
func TestHeldBackFeedLogsAtDebugAndKeepsTheLastPass(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	var buf strings.Builder
	r.svc.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.svc.LastPass = &LastPass{}
	r.svc.LastPass.Mark(r.base)
	down, held := errors.New("engine down"), fmt.Errorf("WTICO/USD M5 bar not stored yet: %w", ErrHeldBack)
	r.feed.err = held
	r.tickNotJudged()
	buf.Reset()

	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	passes := 0
	r.feed.refuse = func(string) error {
		passes++
		if passes == 4 { // three passes are complete
			stop()
		}
		if passes%2 == 0 {
			return held
		}
		return down
	}
	r.svc.Run(ctx, time.Millisecond)
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if !strings.Contains(line, `msg="monitor feed"`) {
			t.Fatalf("only the feed line may be logged: %s", line)
		}
		got = append(got, strings.Fields(line)[1])
	}
	if want := []string{"level=WARN", "level=DEBUG", "level=WARN", "level=DEBUG"}; !slices.Equal(got, want) {
		t.Fatalf("log levels %v, want %v", got, want)
	}
	if age := r.svc.LastPass.AgeSeconds(r.svc.now()); age == nil || *age != 1800 {
		t.Fatalf("the last clean pass must keep its time: %v", age)
	}
}

// One unreadable instrument, listed first, leaves the pass unmarked and does not stop the readable one.
func TestAnUnreadableInstrumentLeavesThePassUnmarkedAndTheOthersJudged(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	openLong(t, r.st, "a2", "XAG/USD", nil)
	if ps, err := r.st.ListPositions(r.ctx, "open", 5); err != nil || len(ps) != 2 || ps[0].Instrument != "XAG/USD" {
		t.Fatalf("the unreadable instrument must come first: %+v %v", ps, err)
	}
	r.bar(0, 99, 99.2, 97.5, 98.5) // through the stop
	r.svc.LastPass = &LastPass{}
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	passes := 0
	r.feed.refuse = func(instrument string) error {
		if instrument != "XAG/USD" {
			return nil
		}
		if passes++; passes == 2 { // the first pass is complete
			stop()
		}
		return errors.New("no market")
	}
	r.svc.Run(ctx, time.Millisecond)
	if r.svc.LastPass.AgeSeconds(r.svc.now()) != nil {
		t.Fatal("a pass with an unread position must not be marked")
	}
	ps, err := r.st.ListPositions(r.ctx, "closed", 5)
	if err != nil || len(ps) != 1 || ps[0].Instrument != "WTICO/USD" || ps[0].ExitReason != "stop" || *ps[0].ExitPrice != 98 {
		t.Fatalf("the readable position fills its stop: %+v %v", ps, err)
	}
	r.tickNotJudged()
	r.feed.refuse = nil
	r.tick()
}

func TestARefusedPositionSaveIsNotACleanPass(t *testing.T) {
	r := newRig(t, &domain.Plan{})
	if _, err := r.st.DB.Exec(`CREATE TRIGGER refuse_save BEFORE UPDATE ON shadow_positions BEGIN SELECT RAISE(ABORT,'refused'); END`); err != nil {
		t.Fatal(err)
	}
	r.bar(0, 100, 100.4, 99.6, 100.2)
	r.tickNotJudged()
	if _, err := r.st.DB.Exec(`DROP TRIGGER refuse_save`); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.pos().BarsHeld != 1 {
		t.Fatal("the next tick saves the position")
	}
}

func TestTripwireWakesTheAgentOnceAndInFlightWakesBlockTheNext(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "adverse_atr", ATR: 1.5}}})
	r.feed.m.ATR = 1
	r.bar(0, 100, 100.2, 98.3, 98.4) // 1.6 ATR against entry, low above the stop
	r.tick()
	r.tick()
	if r.wakeRuns() != 1 || r.pos().Wakes != 1 {
		t.Fatalf("one wake expected: runs=%d wakes=%d", r.wakeRuns(), r.pos().Wakes)
	}
	var trig, payload string
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT ru.trigger, s.payload FROM runs ru JOIN snapshots s ON s.id=ru.snapshot_id WHERE s.source='monitor'`).Scan(&trig, &payload); err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	_ = json.Unmarshal([]byte(payload), &pl)
	w := domain.WakeFromPayload(pl)
	if trig != "tripwire:adverse_atr" || w == nil || w.ID != r.pos().ID || w.Stop != 98 || w.Price != 98.4 || pl["position"] == nil {
		t.Fatalf("trigger %q wake %+v payload %s", trig, w, payload)
	}
	// the tripwire is on a cooldown of five held bars; when it fires again the first wake is still unanswered
	for i := 1; i <= CooldownBars; i++ {
		r.bar(i, 98.4, 98.6, 98.3, 98.4)
	}
	r.tick()
	if r.wakeRuns() != 1 || r.events()["wake_skipped"] != 1 {
		t.Fatalf("runs=%d events=%v", r.wakeRuns(), r.events())
	}
}

func TestNoWakeForADisabledAgentButThePlanStillApplies(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "adverse_atr", ATR: 1.5}}})
	r.feed.m.ATR = 1
	if err := r.st.SetEnabled(r.ctx, "a1", false); err != nil {
		t.Fatal(err)
	}
	r.bar(0, 100, 100.2, 98.3, 98.4) // the tripwire fires on the newest bar
	r.tick()
	if r.wakeRuns() != 0 || r.events()["wake_skipped"] != 1 || r.pos().Status != "open" {
		t.Fatalf("runs=%d events=%v status=%s", r.wakeRuns(), r.events(), r.pos().Status)
	}
	r.bar(1, 98.4, 98.5, 97.5, 97.8) // then the stop fills
	r.tick()
	if r.wakeRuns() != 0 || r.pos().Status != "closed" {
		t.Fatalf("the plan still applies with the agent off: runs=%d status=%s", r.wakeRuns(), r.pos().Status)
	}
}

// A catch-up replays bars that closed earlier. ATR, the Supertrend line and the kill switch are known as of
// now, so they may judge only the newest bar. Otherwise a halt that began a minute ago would close a bar
// that closed before the halt.
func TestCatchUpJudgesEarlierBarsWithoutTodaysKnowledge(t *testing.T) {
	r := newRig(t, &domain.Plan{Trail: &domain.Trail{Kind: "atr", Mult: 2}})
	r.feed.m.ATR, r.feed.m.Halted = 1, true
	r.bar(0, 100, 100.5, 99.8, 100.2)
	r.bar(1, 100.2, 100.6, 99.9, 100.3)
	r.bar(2, 100.3, 100.7, 100.0, 100.4)
	r.tick()
	p := r.pos()
	if p.Status != "closed" || p.ExitReason != "kill_switch" {
		t.Fatalf("the halt applies to the newest bar: %s %s", p.Status, p.ExitReason)
	}
	if p.BarsHeld != 2 || p.ExitTime == nil || !p.ExitTime.Equal(r.base.Add(2*time.Minute)) {
		t.Fatalf("bars before the newest must have passed untouched, exit=%v held=%d", p.ExitTime, p.BarsHeld)
	}
}

func TestSignalIsKnownOnlyWhenItsCandleCloses(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}})
	// an M5 sell flip whose candle opens 2 minutes after the entry closes 7 minutes after it
	r.feed.m.Flips = []Event{{Time: r.base.Add(2 * time.Minute), Dir: -1}}
	for i := 0; i <= 5; i++ {
		r.bar(i, 100, 100.3, 99.7, 100)
	}
	r.tick()
	if r.wakeRuns() != 0 {
		t.Fatal("the flip candle has not closed yet; waking now would use the future")
	}
	for i := 6; i <= 9; i++ {
		r.bar(i, 100, 100.3, 99.7, 100)
	}
	r.tick()
	if r.wakeRuns() != 1 {
		t.Fatalf("the flip became known at minute 7; wakes=%d", r.wakeRuns())
	}
	// a flip in the position's own direction never wakes
	r2 := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}})
	r2.feed.m.Flips = []Event{{Time: r2.base, Dir: 1}}
	for i := 0; i <= 8; i++ {
		r2.bar(i, 100, 100.3, 99.7, 100)
	}
	r2.tick()
	if r2.wakeRuns() != 0 {
		t.Fatal("a flip with the position is not a warning")
	}
}

func TestStaleFeedWakesOnceThenWaitsForBarsAgain(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "feed_stale", Minutes: 10}}})
	r.bar(0, 100, 100.3, 99.7, 100)
	r.tick() // one bar applied; its age at the injected clock is 29 minutes
	r.tick()
	r.tick()
	if r.wakeRuns() != 1 {
		t.Fatalf("a stale feed wakes the agent once: %d", r.wakeRuns())
	}
}

// A stale store holds every position: no bar is judged, no gap is raised, and a feed_stale tripwire past its minutes
// still wakes the agent with the newest stored bar.
func TestStaleStoreHoldsThePositionAndFiresFeedStale(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "feed_stale", Minutes: 10}}})
	r.svc.Feed = EngineFeed{DB: r.st.DB}
	// a fresh M1 bar after the entry, with no M5 store, so the store gate fails; judged, it would fill the stop at 98
	// and raise feed_gap
	at := r.base.Add(2 * time.Minute)
	if _, err := marketdata.Upsert(r.ctx, r.st.DB, "WTICO/USD", "M1", []marketdata.Candle{{Time: at, Open: 99, High: 99, Low: 97, Close: 97.5, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	before := r.pos()
	r.tick()
	p := r.pos()
	if p.Status != "open" || p.BarsHeld != before.BarsHeld || p.LastBarTime != nil || p.Stop != before.Stop || p.NeedsAttention {
		t.Fatalf("a stale store changes no position: %+v", p)
	}
	var trig, payload string
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT ru.trigger, s.payload FROM runs ru JOIN snapshots s ON s.id=ru.snapshot_id WHERE s.source='monitor'`).Scan(&trig, &payload); err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	_ = json.Unmarshal([]byte(payload), &pl)
	if pf, _ := pl["portfolio"].(map[string]any); trig != "tripwire:feed_stale" || pl["close"] != 97.5 || pf["halted"] != nil {
		t.Fatalf("feed_stale wakes with the newest stored close and no kill switch: %q %s", trig, payload)
	}
}

// A stale market with a fresh M1 store judges no bar, so feed_stale counts from the last judged bar (here the entry),
// not from the fresh M1 bar, and still fires past its minutes.
func TestStaleMarketWithAFreshM1StoreFiresFeedStale(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "feed_stale", Minutes: 10}}})
	r.svc.Feed = EngineFeed{DB: r.st.DB}
	// the M1 bar is one minute old at the injected clock; with no M5 store the timeframe gate fails
	if _, err := marketdata.Upsert(r.ctx, r.st.DB, "WTICO/USD", "M1", []marketdata.Candle{{Time: r.base.Add(28 * time.Minute), Open: 99, High: 99, Low: 97, Close: 97.5, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	before := r.pos()
	r.tick()
	p := r.pos()
	if p.Status != "open" || p.BarsHeld != before.BarsHeld || p.LastBarTime != nil || p.Stop != before.Stop || p.NeedsAttention {
		t.Fatalf("a stale market changes no position: %+v", p)
	}
	if r.wakeRuns() != 1 {
		t.Fatalf("feed_stale fires 30 minutes after the entry although M1 is fresh: %d wakes", r.wakeRuns())
	}
}

func TestFlipOnAnyEngineGranularityIsKnownWhenItsCandleCloses(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}})
	r.setGranularity("H2")
	// an H2 sell flip whose candle opens at the base minute closes two hours later
	r.feed.m.Flips = []Event{{Time: r.base, Dir: -1}}
	for i := 0; i <= 118; i++ {
		r.bar(i, 100, 100.3, 99.7, 100)
	}
	r.tick()
	if r.wakeRuns() != 0 {
		t.Fatal("the H2 candle has not closed yet")
	}
	r.bar(119, 100, 100.3, 99.7, 100)
	r.tick()
	if r.wakeRuns() != 1 {
		t.Fatalf("the flip became known when the H2 candle closed; wakes=%d", r.wakeRuns())
	}
}

func TestUnknownGranularityAsksForAttentionAndKeepsTheStop(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}})
	r.setGranularity("5m")
	r.feed.m.Flips = []Event{{Time: r.base, Dir: -1}}
	r.bar(0, 100, 100.3, 99.7, 100)
	r.tick()
	r.bar(1, 100, 100.3, 99.7, 100)
	r.tick()
	if p := r.pos(); !p.NeedsAttention || r.events()["attention"] != 1 || r.wakeRuns() != 0 {
		t.Fatalf("attention=%v events=%v wakes=%d", p.NeedsAttention, r.events(), r.wakeRuns())
	}
	r.bar(2, 99, 99.2, 97.5, 98.5)
	r.tick()
	if p := r.pos(); p.Status != "closed" || p.ExitReason != "stop" {
		t.Fatalf("the stop still applies: %s %v", p.Status, p.ExitReason)
	}
}

func TestAWindowThatNoLongerReachesTheLastBarIsAFeedGap(t *testing.T) {
	r := newRig(t, nil)
	r.bar(0, 100, 100.3, 99.7, 100)
	r.tick()
	if r.pos().NeedsAttention {
		t.Fatal("a contiguous window is no gap")
	}
	// the monitor was away longer than the feed's window: the oldest bar it now sees is hours later
	r.feed.m.Bars = nil
	r.bar(200, 100, 100.3, 99.7, 100)
	r.bar(201, 100, 100.3, 99.7, 100)
	r.tick()
	r.bar(202, 100, 100.3, 99.7, 100)
	r.tick()
	p := r.pos()
	if !p.NeedsAttention || r.events()["feed_gap"] != 1 || p.LastBarTime == nil || !p.LastBarTime.Equal(r.base.Add(202*time.Minute)) {
		t.Fatalf("attention=%v events=%v last=%v", p.NeedsAttention, r.events(), p.LastBarTime)
	}
}

// setGranularity moves the agent and its position to another timeframe, so wakes still match the agent.
func (r *rig) setGranularity(g string) {
	r.t.Helper()
	for _, q := range []string{`UPDATE agents SET granularity=$1 WHERE id='a1'`, `UPDATE shadow_positions SET granularity=$1 WHERE agent_id='a1'`} {
		if _, err := r.st.DB.ExecContext(r.ctx, q, g); err != nil {
			r.t.Fatal(err)
		}
	}
}

// An agent re-posted with another market keeps its open position. A tripwire wake then matches no agent, and the
// stored snapshot would make every retry a no-op, so the position must ask for attention and keep its stop.
func TestWakeForAnAgentThatMovedMarketsAsksForAttention(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "adverse_atr", ATR: 1.5}}})
	r.feed.m.ATR = 1
	if err := r.st.UpsertAgent(r.ctx, queue.Agent{ID: "a1", Name: "a1", Instrument: "XAG/USD", Granularity: "H1", Runtime: "mock",
		AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	r.bar(0, 100, 100.2, 98.3, 98.4) // the tripwire fires on the newest bar
	r.tick()
	p := r.pos()
	if r.wakeRuns() != 0 || !p.NeedsAttention || r.events()["attention"] != 1 || r.events()["wake_skipped"] != 0 || p.Status != "open" {
		t.Fatalf("runs=%d attention=%v events=%v status=%s", r.wakeRuns(), p.NeedsAttention, r.events(), p.Status)
	}
	var why string
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT payload->>'why' FROM position_events WHERE kind='attention'`).Scan(&why); err != nil || !strings.Contains(why, "no longer matches this position") {
		t.Fatalf("the attention event has the reason %q: %v", why, err)
	}
	r.bar(1, 98.4, 98.5, 97.5, 97.8) // the stop still fills
	r.tick()
	if r.pos().Status != "closed" {
		t.Fatalf("the plan still applies: status=%s", r.pos().Status)
	}
}

// A wake over the size cap hits the same cap on every retry, so it is handled once: no run, attention on the position.
func TestAWakeOverTheSizeCapAsksForAttentionAndIsNotRetried(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "adverse_atr", ATR: 1.5}}})
	r.feed.m.ATR = 1
	// each control byte escapes to six, so the frozen strategy alone is over the cap
	name := fmt.Sprintf("Long-%d", time.Now().UnixNano())
	if _, err := r.st.DB.ExecContext(r.ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES ($1,1,$2,'test',$3,true,false,false)`,
		name, strings.Repeat("\x01", queue.MaxSnapshotBytes/6+1), db.TS(time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := r.st.UpsertAgent(r.ctx, queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", StrategyName: name,
		AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	r.bar(0, 100, 100.2, 98.3, 98.4) // the tripwire fires on the newest bar
	r.tick()
	p := r.pos()
	if r.wakeRuns() != 0 || !p.NeedsAttention || r.events()["wake_refused"] != 1 || len(p.LastFired) != 1 || p.Status != "open" {
		t.Fatalf("runs=%d attention=%v events=%v fired=%v status=%s", r.wakeRuns(), p.NeedsAttention, r.events(), p.LastFired, p.Status)
	}
	r.bar(1, 98.4, 98.6, 98.3, 98.4) // still 1.6 ATR against the entry, inside the cooldown
	r.tick()
	if r.wakeRuns() != 0 || r.events()["wake_refused"] != 1 {
		t.Fatalf("a refused wake is not retried: runs=%d events=%v", r.wakeRuns(), r.events())
	}
}

func TestAWakeThatCouldNotBeEnqueuedIsRetriedOnTheNextTick(t *testing.T) {
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{{Kind: "adverse_atr", ATR: 1.5}}})
	r.feed.m.ATR = 1
	broken := true
	// an empty payload makes the enqueue fail
	r.svc.Enrich = func(_ context.Context, _ queue.Agent, raw json.RawMessage) (json.RawMessage, error) {
		if broken {
			return json.RawMessage{}, nil
		}
		return raw, nil
	}
	r.bar(0, 100, 100.2, 98.3, 98.4)
	r.tick()
	if r.wakeRuns() != 0 || len(r.pos().LastFired) != 0 {
		t.Fatalf("a failed enqueue must leave no cooldown mark: runs=%d fired=%v", r.wakeRuns(), r.pos().LastFired)
	}
	broken = false
	r.bar(1, 98.4, 98.6, 98.3, 98.4) // still 1.6 ATR against the entry
	r.tick()
	if r.wakeRuns() != 1 || r.pos().Wakes != 1 || len(r.pos().LastFired) != 1 {
		t.Fatalf("the next tick must wake: runs=%d wakes=%d fired=%v", r.wakeRuns(), r.pos().Wakes, r.pos().LastFired)
	}
}

// A wake can replace the tripwires while a tick still holds the marks it loaded. The tick's later save
// must not bring those marks back, or a replacement with the same parameters stays on cooldown.
func TestAStaleSaveDoesNotPutAReplacedTripwireOnCooldown(t *testing.T) {
	tw := domain.Tripwire{Kind: "adverse_atr", ATR: 1.5}
	r := newRig(t, &domain.Plan{Tripwires: []domain.Tripwire{tw}})
	r.feed.m.ATR = 1
	r.bar(0, 100, 100.2, 98.3, 98.4) // 1.6 ATR against entry: the tripwire fires and its wake is enqueued
	r.tick()
	stale := r.pos() // what a tick holds when the wake is answered
	if len(stale.LastFired) != 1 || r.wakeRuns() != 1 {
		t.Fatalf("one mark and one wake expected: fired=%v runs=%d", stale.LastFired, r.wakeRuns())
	}
	c, err := r.st.Claim(r.ctx, "w", []string{"mock"})
	if err != nil || c == nil {
		t.Fatal("claim the wake", err)
	}
	if _, err := r.st.Complete(r.ctx, c.Attempt.ID, c.Attempt.Fence, queue.CompleteInput{Proposal: &domain.Decision{Action: "set_tripwires",
		PositionID: stale.ID, Tripwires: []domain.Tripwire{tw}, Reasoning: "same wire, fresh start"}}); err != nil {
		t.Fatal(err)
	}
	if p := r.pos(); len(p.LastFired) != 0 || r.events()["tripwires"] != 1 {
		t.Fatalf("set_tripwires must reset the marks: fired=%v events=%v", p.LastFired, r.events())
	}
	if _, err := r.st.SavePosition(r.ctx, stale); err != nil {
		t.Fatal(err)
	}
	after := r.pos()
	if len(after.LastFired) != 0 {
		t.Fatalf("the stale save brought back the old marks: %v", after.LastFired)
	}
	res := Step(fromQueue(after), Bar{Time: r.base.Add(time.Minute), Open: 98.4, High: 98.6, Low: 98.3, Close: 98.4}, Env{ATR: 1})
	if res.Exit != nil || len(res.Fired) != 1 || Key(res.Fired[0]) != Key(tw) {
		t.Fatalf("the replacement must fire on its next qualifying bar: %+v", res)
	}

	// A second identical replacement must bump the reset counter again, or a save loaded
	// between the two replacements would bring its marks back.
	r.bar(1, 98.4, 98.6, 98.3, 98.4) // still 1.6 ATR against the entry: the replacement fires and wakes again
	r.tick()
	between := r.pos() // loaded after the first replacement, before the second
	if len(between.LastFired) != 1 || r.wakeRuns() != 2 {
		t.Fatalf("the replacement must mark and wake: fired=%v runs=%d", between.LastFired, r.wakeRuns())
	}
	c, err = r.st.Claim(r.ctx, "w", []string{"mock"})
	if err != nil || c == nil {
		t.Fatal("claim the second wake", err)
	}
	if _, err := r.st.Complete(r.ctx, c.Attempt.ID, c.Attempt.Fence, queue.CompleteInput{Proposal: &domain.Decision{Action: "set_tripwires",
		PositionID: between.ID, Tripwires: []domain.Tripwire{tw}, Reasoning: "same wire again"}}); err != nil {
		t.Fatal(err)
	}
	var rev int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT plan->>'tripwiresRev' FROM shadow_positions WHERE id=$1`, between.ID).Scan(&rev); err != nil || rev != 2 {
		t.Fatalf("two replacements must leave the reset counter at 2: rev=%d err=%v", rev, err)
	}
	if _, err := r.st.SavePosition(r.ctx, between); err != nil {
		t.Fatal(err)
	}
	if p := r.pos(); len(p.LastFired) != 0 {
		t.Fatalf("a save loaded before the second replacement brought back its marks: %v", p.LastFired)
	}
}
