package alert

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mfittko/market-signals/platform/internal/domain"
)

// maxAttempts is the retry bound: a row that fails its third attempt ends failed.
const maxAttempts = 3

// Dispatcher sends due delivery rows through their adapters. It runs in the api process, which holds the
// stack lock, so one dispatcher runs per database; concurrent dispatchers still send each claim once.
type Dispatcher struct {
	Pool     *pgxpool.Pool
	Adapters []Adapter
	Log      *slog.Logger
	Now      func() time.Time // nil means time.Now; tests inject a clock
	Timeout  time.Duration    // per send; 0 means 5 seconds, the Node Pushover bound
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Dispatcher) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return 5 * time.Second
}

// Run ticks until ctx ends. A failed tick is logged and the next tick retries.
func (d *Dispatcher) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := d.Tick(ctx); err != nil && ctx.Err() == nil {
				d.Log.Error("alert dispatch tick failed", "err", err)
			}
		}
	}
}

// Tick sends due rows one claim at a time until none is due, so every send runs inside its own lease. It
// returns the first database error.
func (d *Dispatcher) Tick(ctx context.Context) error {
	byName := map[string]Adapter{}
	var names []string
	for _, a := range d.Adapters {
		byName[a.Name()] = a
		names = append(names, a.Name())
	}
	for {
		now := d.now()
		c, err := claim(ctx, d.Pool, now, names)
		if err != nil || c == nil {
			return err
		}
		if err := d.deliver(ctx, byName[c.adapter], c, now); err != nil {
			return err
		}
	}
}

// deliver sends one claimed row and writes its outcome. A stale row or an unknown timeframe ends failed
// without a send. A failed send is retried 10 and then 20 seconds later, and ends failed at attempt 3. A send
// that fails after shutdown cancelled ctx is no outcome: the row stays pending under its lease, like a crash.
func (d *Dispatcher) deliver(ctx context.Context, a Adapter, c *claimed, now time.Time) error {
	late, err := stale(c.event, now)
	switch {
	case err != nil:
	case late:
		err = errors.New("stale")
	default:
		if err = d.send(ctx, a, c.event); err == nil {
			return finish(ctx, d.Pool, c, "sent", now, "")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.attempts < maxAttempts {
			d.Log.Warn("alert delivery attempt failed", "alert", c.alertID, "adapter", c.adapter, "attempt", c.attempts, "err", err)
			return finish(ctx, d.Pool, c, "pending", now.Add(10*time.Second<<(c.attempts-1)), err.Error())
		}
	}
	d.Log.Error("alert delivery failed", "alert", c.alertID, "adapter", c.adapter, "attempt", c.attempts, "err", err)
	return finish(ctx, d.Pool, c, "failed", now, err.Error())
}

// send bounds one adapter call by the dispatcher deadline. It also returns at the deadline when the adapter
// ignores ctx; that call's goroutine ends when the adapter returns. A shutdown cancel reaches the adapter through
// ctx, but send still waits, up to the deadline, for the adapter's own result, so a send that completed reports it.
func (d *Dispatcher) send(ctx context.Context, a Adapter, ev Event) error {
	ctx, cancel := context.WithTimeout(ctx, d.timeout())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Send(ctx, ev) }()
	deadline := time.NewTimer(d.timeout())
	defer deadline.Stop()
	select {
	case err := <-done:
		return err
	case <-deadline.C:
		return context.DeadlineExceeded
	}
}

// stale reports whether the bar is more than 3 bars of its timeframe old at now.
func stale(ev Event, now time.Time) (bool, error) {
	bar, err := domain.GranularityDuration(ev.Timeframe)
	if err != nil {
		return false, err
	}
	return now.Sub(ev.BarTime) > 3*bar, nil
}
