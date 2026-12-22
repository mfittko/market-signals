package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// maxBuckets caps the buckets one granularity runs after an outage, the current bucket included.
const maxBuckets = 12

// Cycle is one n-minute bucket of one granularity, the minutes [Start, End).
type Cycle struct {
	Granularity string
	Minutes     int
	Bucket      int64
	Start, End  time.Time
	At          time.Time // the tick time that started the cycle; End not after At marks a catch-up bucket
}

// Hook is one step of a cycle. Run gets the cycle deadline in ctx and must return when ctx ends; the runner waits
// for it, so a hook that ignores ctx holds its granularity. A bucket may run again after a crash, a stop or a failed
// finish write, so Run must be idempotent per granularity and bucket.
type Hook struct {
	Name string // a non-empty code constant without a comma; health splits the stored names on commas
	Run  func(ctx context.Context, c Cycle) error
}

// Runner runs Hooks once per due bucket of each watched granularity and keeps one cycle_cursor row per granularity
// as its cursor and health record. Missed buckets catch up, at most maxBuckets of them. Co-due granularities run
// concurrently, one cycle at a time each. Log must be non-nil. Tick is not safe for concurrent use; Run calls it
// from one goroutine.
type Runner struct {
	DB    *sql.DB
	Hooks []Hook
	Log   *slog.Logger
	Now   func() time.Time // nil means time.Now

	deadline time.Duration // 0 means n minutes minus 15 s; tests shorten it
	mu       sync.Mutex
	inFlight map[string]bool
	wg       sync.WaitGroup
}

// Run ticks 50 s after every whole minute until ctx ends, then waits for the cycles in flight.
func (r *Runner) Run(ctx context.Context) {
	defer r.Wait()
	for {
		now := r.now()
		t := time.NewTimer(nextTick(now).Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := r.Tick(ctx, r.now()); err != nil && ctx.Err() == nil {
			r.Log.Error("cycle runner tick failed", "err", err)
		}
	}
}

// Wait returns when every cycle that Tick started has returned. Wait must not run concurrently with Run or Tick; a
// Run caller waits for Run to return instead.
func (r *Runner) Wait() { r.wg.Wait() }

// Give the keeper's sequential sweep 45 s from its +5 s tick to store closed M1 bars.
func nextTick(now time.Time) time.Time {
	t := now.Truncate(time.Minute).Add(50 * time.Second)
	if !t.After(now) {
		t = t.Add(time.Minute)
	}
	return t
}

// Tick starts, for each granularity that is not in flight, a goroutine that runs its due buckets oldest first, and
// returns without waiting for them. It returns a settings read error, or the first cursor read error after it has
// tried every granularity.
func (r *Runner) Tick(ctx context.Context, now time.Time) error {
	snap, err := settings.Load(ctx, r.DB)
	if err != nil {
		return err
	}
	var first error
	for _, gran := range Granularities(snap.Values) {
		r.mu.Lock()
		busy := r.inFlight[gran]
		r.mu.Unlock()
		if busy {
			continue
		}
		n := Cadence(snap.Values, gran)
		buckets, err := r.due(ctx, gran, n, now)
		if err != nil {
			if ctx.Err() == nil {
				r.Log.Error("cycle cursor read failed", "granularity", gran, "err", err)
			}
			if first == nil {
				first = err
			}
			continue
		}
		if len(buckets) == 0 {
			continue
		}
		r.mu.Lock()
		if r.inFlight == nil {
			r.inFlight = map[string]bool{}
		}
		r.inFlight[gran] = true
		r.mu.Unlock()
		r.wg.Add(1)
		go func() {
			defer func() {
				r.mu.Lock()
				delete(r.inFlight, gran)
				r.mu.Unlock()
				r.wg.Done()
			}()
			for _, b := range buckets {
				start := time.Unix(b*int64(n)*60, 0).UTC()
				c := Cycle{Granularity: gran, Minutes: n, Bucket: b, Start: start, End: start.Add(time.Duration(n) * time.Minute), At: now}
				if !r.cycle(ctx, c) {
					return
				}
			}
		}()
	}
	return first
}

// due lists the buckets of gran to run at now, oldest first.
func (r *Runner) due(ctx context.Context, gran string, n int, now time.Time) ([]int64, error) {
	var minutes int
	var last int64
	var unfinished bool
	err := r.DB.QueryRowContext(ctx, `SELECT minutes, bucket, finished_at IS NULL FROM cycle_cursor WHERE granularity = ?`,
		gran).Scan(&minutes, &last, &unfinished)
	cur := Bucket(now, n)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && minutes != n) {
		// No usable cursor: start as Node does, at an in-phase minute, with the current bucket only.
		if now.UTC().Minute()%n == 1%n {
			return []int64{cur}, nil
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	from := last + 1
	if unfinished { // the cycle of last never finished: a crash or a stop mid-cycle
		from = last
	}
	if lo := cur - maxBuckets + 1; from < lo {
		r.Log.Warn("cycle runner skipped buckets after an outage", "granularity", gran, "skipped", lo-from)
		from = lo
	}
	var out []int64
	for b := from; b <= cur; b++ {
		if t, ok := InPhase(b, n); ok && !t.After(now) {
			out = append(out, b)
		}
	}
	return out, nil
}

// cycle runs every hook for c and records the outcome. It returns false when the next bucket must wait for a later
// tick: a cursor write failed or ctx ended. The start write keeps outcome and detail, so they always describe the
// last finished cycle while the next one runs.
func (r *Runner) cycle(ctx context.Context, c Cycle) bool {
	err := db.Write(ctx, r.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO cycle_cursor (granularity, minutes, bucket, started_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (granularity) DO UPDATE SET minutes = excluded.minutes, bucket = excluded.bucket,
			started_at = excluded.started_at, finished_at = NULL`,
			c.Granularity, c.Minutes, c.Bucket, db.TS(r.now()))
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Error("cycle start write failed", "granularity", c.Granularity, "bucket", c.Bucket, "err", err)
		}
		return false
	}

	limit := r.deadline
	if limit == 0 {
		limit = time.Duration(c.Minutes)*time.Minute - 15*time.Second
	}
	hctx, cancel := context.WithTimeout(ctx, limit)
	var failed []string
	for _, h := range r.Hooks {
		if hctx.Err() != nil {
			break // a later hook would only see an ended context
		}
		if err := runHook(hctx, h, c); err != nil {
			failed = append(failed, h.Name)
			r.Log.Error("cycle hook failed", "hook", h.Name, "granularity", c.Granularity, "bucket", c.Bucket, "err", err)
		}
	}
	late := errors.Is(hctx.Err(), context.DeadlineExceeded)
	cancel()
	if ctx.Err() != nil {
		return false // no finish write, so a restart reruns this bucket
	}

	outcome, detail := "ok", sql.NullString{}
	switch {
	case late:
		outcome = "deadline"
	case len(failed) > 0:
		outcome, detail = "hook_error", sql.NullString{String: strings.Join(failed, ","), Valid: true}
	}
	wctx := context.WithoutCancel(ctx)
	err = db.Write(wctx, r.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx, `UPDATE cycle_cursor SET finished_at = ?, outcome = ?, detail = ?
			WHERE granularity = ? AND bucket = ?`, db.TS(r.now()), outcome, detail, c.Granularity, c.Bucket)
		return err
	})
	if err != nil {
		r.Log.Error("cycle finish write failed", "granularity", c.Granularity, "bucket", c.Bucket, "err", err)
		return false
	}
	return true
}

// runHook turns a hook panic into its error.
func runHook(ctx context.Context, h Hook, c Cycle) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return h.Run(ctx, c)
}

// Bounded returns when fn returns or ctx ends, and turns a panic of fn into its error. db.Write waits for the lock
// without regard to ctx, so a blocked fn stays behind until it gets the lock. A transaction of fn that uses ctx and has
// not started its commit when ctx ends writes nothing.
func Bounded(ctx context.Context, fn func() error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
