package alert

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// clock is the injected dispatcher clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

// newClock starts a minute ahead of the wall clock, so a row that Enqueue made due at the database now() is due.
func newClock() *clock { return &clock{t: time.Now().Truncate(time.Second).Add(time.Minute)} }

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

// fakeAdapter stands in for Pushover. It fails its first fail calls and, when block is set, blocks on it and
// ignores ctx. When meet is set, the first call runs it before it returns.
type fakeAdapter struct {
	clk   *clock
	fail  int
	block chan struct{}
	meet  func()
	mu    sync.Mutex
	calls []time.Time
	ids   []string
}

func (f *fakeAdapter) Name() string { return PushoverName }

func (f *fakeAdapter) Send(_ context.Context, ev Event) error {
	f.mu.Lock()
	f.calls = append(f.calls, f.clk.now())
	f.ids = append(f.ids, ev.ID())
	n := len(f.calls)
	f.mu.Unlock()
	if f.meet != nil && n == 1 {
		f.meet()
	}
	if f.block != nil {
		<-f.block
	}
	if n <= f.fail {
		return fmt.Errorf("fake failure %d", n)
	}
	return nil
}

func (f *fakeAdapter) sent() ([]time.Time, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.calls...), append([]string(nil), f.ids...)
}

func testEvent(bar time.Time) Event {
	return Event{Kind: "supertrend-flip", Instrument: "WTICO/USD", Timeframe: "M5", BarTime: bar, Message: "WTI SELL @ 88.0",
		DeepLink: DeepLink("", "WTICO/USD", "M5", bar, "supertrend-flip")}
}

// shutdownAdapter cancels the dispatcher's parent ctx during its send, as an api shutdown does, then returns err.
type shutdownAdapter struct {
	cancel context.CancelFunc
	err    error
	calls  int
}

func (s *shutdownAdapter) Name() string { return PushoverName }

func (s *shutdownAdapter) Send(context.Context, Event) error {
	s.calls++
	s.cancel()
	return s.err
}

func enablePushover(t *testing.T, pool *sql.DB, on any) {
	t.Helper()
	if _, _, err := settings.Write(context.Background(), pool, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": on}, nil); err != nil {
		t.Fatal(err)
	}
}

// enqueue commits one Enqueue with Pushover enabled.
func enqueue(t *testing.T, pool *sql.DB, ev Event) {
	t.Helper()
	ctx := context.Background()
	enablePushover(t, pool, "1")
	if err := db.Write(ctx, pool, func(tx *sql.Tx) error { return Enqueue(ctx, tx, ev) }); err != nil {
		t.Fatal(err)
	}
}

type stored struct {
	status    string
	attempts  int
	lastError string
}

func row(t *testing.T, pool *sql.DB, id, adapter string) stored {
	t.Helper()
	var r stored
	if err := pool.QueryRowContext(context.Background(), `SELECT status, attempts, COALESCE(last_error, '') FROM alert_deliveries
		WHERE alert_id = $1 AND adapter = $2`, id, adapter).Scan(&r.status, &r.attempts, &r.lastError); err != nil {
		t.Fatal(err)
	}
	return r
}

func dispatcher(pool *sql.DB, clk *clock, a Adapter) *Dispatcher {
	return &Dispatcher{DB: pool, Adapters: []Adapter{a}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: clk.now}
}

func tick(t *testing.T, d *Dispatcher) {
	t.Helper()
	if err := d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStale(t *testing.T) {
	bar := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		tf      string
		age     time.Duration
		want    bool
		wantErr bool
	}{
		{"M5", 15 * time.Minute, false, false},
		{"M5", 15*time.Minute + time.Second, true, false},
		{"H1", 3 * time.Hour, false, false},
		{"H1", 3*time.Hour + time.Second, true, false},
		{"D", time.Minute, false, true},
	} {
		got, err := stale(Event{Timeframe: c.tf, BarTime: bar}, bar.Add(c.age))
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s %s: got %v %v", c.tf, c.age, got, err)
		}
	}
}

func TestHangingAdapterDoesNotDelayEnqueueAndEndsAtTheDeadline(t *testing.T) {
	if got := (&Dispatcher{}).timeout(); got != 5*time.Second {
		t.Fatalf("default deadline %s, want 5s", got)
	}
	pool := testutil.DB(t)
	clk := newClock()
	f := &fakeAdapter{clk: clk, block: make(chan struct{})}
	t.Cleanup(func() { close(f.block) })
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	if calls, _ := f.sent(); len(calls) != 0 {
		t.Fatalf("Enqueue called an adapter %d times", len(calls))
	}
	d := dispatcher(pool, clk, f)
	d.Timeout = 50 * time.Millisecond
	start := time.Now()
	tick(t, d)
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("Tick took %s with a 50ms deadline", el)
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "pending" || r.attempts != 1 || r.lastError != context.DeadlineExceeded.Error() {
		t.Fatalf("row %+v", r)
	}
}

// onBoth runs test on SQLite and on Postgres, because production stays on Postgres until the switch.
// testutil.Pool empties alert_deliveries and settings first.
func onBoth(t *testing.T, test func(*testing.T, *sql.DB)) {
	t.Run("sqlite", func(t *testing.T) { test(t, testutil.DB(t)) })
	t.Run("postgres", func(t *testing.T) { test(t, queue.New(testutil.Pool(t)).DB) })
}

func TestFailingAdapterIsRetriedAfter10And20Seconds(t *testing.T) { onBoth(t, failingAdapterIsRetried) }

func failingAdapterIsRetried(t *testing.T, pool *sql.DB) {
	clk := newClock()
	f := &fakeAdapter{clk: clk, fail: 2}
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	d := dispatcher(pool, clk, f)
	t0 := clk.now()
	for _, step := range []time.Duration{0, 9 * time.Second, time.Second, 19 * time.Second, time.Second} {
		clk.add(step)
		tick(t, d)
	}
	calls, _ := f.sent()
	if len(calls) != 3 || calls[0] != t0 || calls[1].Sub(calls[0]) != 10*time.Second || calls[2].Sub(calls[1]) != 20*time.Second {
		t.Fatalf("calls %v, want 3 calls at t0, +10s, +30s", calls)
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "sent" || r.attempts != 3 || r.lastError != "fake failure 2" {
		t.Fatalf("row %+v", r)
	}
	want := []Delivery{{Adapter: PushoverName, Status: "sent", Attempts: 3, LastError: "fake failure 2"}}
	if got, err := Deliveries(context.Background(), pool, ev.ID()); err != nil || !slices.Equal(got, want) {
		t.Fatalf("deliveries %+v %v", got, err)
	}
}

func TestAlwaysFailingAdapterEndsFailedAfterAttempt3(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	f := &fakeAdapter{clk: clk, fail: 100}
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	d := dispatcher(pool, clk, f)
	for _, step := range []time.Duration{0, 10 * time.Second, 20 * time.Second, time.Hour} {
		clk.add(step)
		tick(t, d)
	}
	if calls, _ := f.sent(); len(calls) != 3 {
		t.Fatalf("%d calls, want 3", len(calls))
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "failed" || r.attempts != 3 || r.lastError != "fake failure 3" {
		t.Fatalf("row %+v", r)
	}
}

func TestLateAlertIsFailedStaleWithoutSend(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	f := &fakeAdapter{clk: clk}
	ev := testEvent(clk.now().Add(-15*time.Minute - time.Second))
	enqueue(t, pool, ev)
	tick(t, dispatcher(pool, clk, f))
	if calls, _ := f.sent(); len(calls) != 0 {
		t.Fatalf("a stale alert was sent %d times", len(calls))
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "failed" || r.attempts != 1 || r.lastError != "stale" {
		t.Fatalf("row %+v", r)
	}
}

// An alert whose age cannot be checked is never sent.
func TestUnknownTimeframeIsFailedWithoutSend(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	f := &fakeAdapter{clk: clk}
	ev := testEvent(clk.now())
	ev.Timeframe = "D"
	enqueue(t, pool, ev)
	tick(t, dispatcher(pool, clk, f))
	if calls, _ := f.sent(); len(calls) != 0 {
		t.Fatalf("an alert with an unknown timeframe was sent %d times", len(calls))
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "failed" || r.attempts != 1 {
		t.Fatalf("row %+v", r)
	}
}

// A send that shutdown cuts off at attempt 3 is no failure: nothing is logged as failed and the row stays pending.
func TestShutdownDuringTheLastAttemptKeepsTheRowPending(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	d := dispatcher(pool, clk, &fakeAdapter{clk: clk, fail: 100})
	for _, step := range []time.Duration{0, 10 * time.Second} {
		clk.add(step)
		tick(t, d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var log strings.Builder
	d = dispatcher(pool, clk, &shutdownAdapter{cancel: cancel, err: errors.New("connection reset")})
	d.Log = slog.New(slog.NewTextHandler(&log, nil))
	clk.add(20 * time.Second)
	if err := d.Tick(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Tick returned %v, want context.Canceled", err)
	}
	if strings.Contains(log.String(), "alert delivery") {
		t.Fatalf("a shutdown was logged as a failed delivery: %s", log.String())
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "pending" || r.attempts != 3 {
		t.Fatalf("row %+v", r)
	}
}

// A send that completes as shutdown starts still records sent, so the restarted api does not send it again.
func TestSendCompletedAtShutdownIsRecordedSent(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &shutdownAdapter{cancel: cancel}
	if err := dispatcher(pool, clk, a).Tick(ctx); err == nil {
		t.Fatal("Tick returned nil, want the next claim to fail on the cancelled ctx")
	}
	if a.calls != 1 {
		t.Fatalf("%d sends, want 1", a.calls)
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "sent" || r.attempts != 1 {
		t.Fatalf("row %+v", r)
	}
}

func TestClaimedRowIsSentAfterTheLease(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	clk := newClock()
	f := &fakeAdapter{clk: clk}
	ev := testEvent(clk.now())
	enqueue(t, pool, ev)
	// a dispatcher claims the row and dies before its status write
	if c, err := claim(ctx, pool, clk.now(), []string{PushoverName}); err != nil || c == nil {
		t.Fatal(c, err)
	}
	d := dispatcher(pool, clk, f)
	clk.add(29 * time.Second)
	tick(t, d)
	if calls, _ := f.sent(); len(calls) != 0 {
		t.Fatal("sent inside the lease")
	}
	clk.add(time.Second)
	tick(t, d)
	if calls, _ := f.sent(); len(calls) != 1 {
		t.Fatalf("%d sends after the lease, want 1", len(calls))
	}
	if r := row(t, pool, ev.ID(), PushoverName); r.status != "sent" || r.attempts != 2 {
		t.Fatalf("row %+v", r)
	}
}

func TestTwoDispatchersSendEachRowOnce(t *testing.T) {
	pool := testutil.DB(t)
	clk := newClock()
	var want []string
	for i := range 20 {
		ev := testEvent(clk.now())
		ev.Kind = fmt.Sprintf("kind-%d", i)
		enqueue(t, pool, ev)
		want = append(want, ev.ID())
	}
	// The first send of each dispatcher waits until both hold a claim, so the two claims overlap in every run. The
	// wait is bounded below the 5 s send deadline and fails the test on timeout.
	var mu sync.Mutex
	arrived, both := 0, make(chan struct{})
	meet := func() {
		mu.Lock()
		if arrived++; arrived == 2 {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(3 * time.Second):
			t.Error("the two dispatchers never held claims at the same time")
		}
	}
	a, b := &fakeAdapter{clk: clk, meet: meet}, &fakeAdapter{clk: clk, meet: meet}
	var wg sync.WaitGroup
	for _, f := range []*fakeAdapter{a, b} {
		wg.Go(func() {
			if err := dispatcher(pool, clk, f).Tick(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	_, ia := a.sent()
	_, ib := b.sent()
	count := map[string]int{}
	for _, id := range append(ia, ib...) {
		count[id]++
	}
	for _, id := range want {
		if count[id] != 1 {
			t.Errorf("%s sent %d times", id, count[id])
		}
	}
	if len(count) != len(want) {
		t.Errorf("sent %d distinct alerts, want %d", len(count), len(want))
	}
}
