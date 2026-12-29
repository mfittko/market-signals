package watch

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const (
	hookLimit   = 5 * time.Second
	tickBars    = marketdata.SignalWindow + 240 // the window of the first bar and the four hours of a watch
	impulseBars = 3                             // the stale limit of the alert dispatcher
	longestBar  = 99 * time.Hour                // H99, the longest timeframe of domain.GranularityDuration
)

// Hook ticks the active watches and passes them the stored impulses of the followed instruments in each M1 cycle. It
// idles unless Go owns the alerts, because only then Go stores impulses and judged flips. It runs after the flips,
// because a flip that was sent, or that passed the filter while its pair was muted, changes the judged alert of its bar.
// It ends after hookLimit, so the bot keeps most of the cycle deadline.
func Hook(d *sql.DB) scheduler.Hook { return hook(d, hookLimit) }

func hook(d *sql.DB, limit time.Duration) scheduler.Hook {
	return scheduler.Hook{Name: "watch", Run: func(ctx context.Context, c scheduler.Cycle) error {
		if c.Granularity != "M1" {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		cfg, err := settings.Load(ctx, d)
		if err != nil || cfg.Values[settings.JobOwnerKey("alerts")] != "go" {
			return err
		}
		deadlines, err := hardDeadlines(ctx, d)
		if err != nil {
			return err
		}
		followed := scheduler.Watched(cfg.Values, "M1")
		instruments := slices.AppendSeq(slices.Clone(followed), maps.Keys(deadlines))
		slices.Sort(instruments)
		var errs []error
		for _, inst := range slices.Compact(instruments) {
			if err := ctx.Err(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", inst, err))
				break
			}
			deadline, active := deadlines[inst]
			err := scheduler.Bounded(ctx, func() error {
				if active {
					// A failed tick skips the impulses, because the watch may have to end before they open the next one.
					if err := tickStored(ctx, d, inst, c.Start, deadline); err != nil {
						return err
					}
				}
				if !slices.Contains(followed, inst) {
					return nil
				}
				return takeImpulses(ctx, d, inst, c.Start)
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", inst, err))
			}
		}
		return errors.Join(errs...)
	}}
}

// hardDeadlines returns the hard deadline of each active watch by instrument.
func hardDeadlines(ctx context.Context, d *sql.DB) (map[string]time.Time, error) {
	rows, err := d.QueryContext(ctx, `SELECT instrument,hard_deadline FROM watches WHERE state IN ('open','waiting for data')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var inst, deadline string
		if err := rows.Scan(&inst, &deadline); err != nil {
			return nil, err
		}
		if out[inst], err = time.Parse(time.RFC3339Nano, deadline); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

func tickStored(ctx context.Context, d *sql.DB, inst string, start, hardDeadline time.Time) error {
	end := start
	if hardDeadline.Before(end) {
		end = hardDeadline
	}
	cs, err := marketdata.Through(ctx, d, inst, "M1", end.Add(-time.Minute), tickBars)
	if err != nil {
		return err
	}
	return Tick(ctx, d, start, inst, marketdata.IndicatorCandles(cs))
}

// takeImpulses passes each current impulse without a trigger row to Impulse, by close time and then by the shorter
// timeframe. The no-trade gate, the fold and a muted pair stop the alert of an impulse and not its watch, so notified is
// not read.
func takeImpulses(ctx context.Context, d *sql.DB, inst string, start time.Time) error {
	// The lower bound keeps old impulses without a trigger row, such as imported ones, out of the result. The exact age
	// limit per timeframe follows below.
	rows, err := d.QueryContext(ctx, `SELECT granularity,time,signal FROM signals s
		WHERE instrument=? AND kind='volume-impulse' AND time>=? AND time<? AND NOT EXISTS (SELECT 1 FROM watch_triggers
			WHERE instrument=s.instrument AND granularity=s.granularity AND bar_time=s.time)`,
		inst, db.TS(start.Add(-impulseBars*longestBar)), db.TS(start))
	if err != nil {
		return err
	}
	defer rows.Close()
	type impulse struct {
		alert.Signal
		bar time.Duration
	}
	var current []impulse
	for rows.Next() {
		i := impulse{Signal: alert.Signal{Instrument: inst, Kind: "volume-impulse"}}
		if err := rows.Scan(&i.Granularity, &i.Time, &i.Signal.Signal); err != nil {
			return err
		}
		if i.bar, err = domain.GranularityDuration(i.Granularity); err != nil {
			continue // an imported row can have a timeframe that Go does not know, and it has no close time
		}
		if !i.Time.Add(i.bar).After(start) && !i.Time.Before(start.Add(-impulseBars*i.bar)) {
			current = append(current, i)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	slices.SortFunc(current, func(a, b impulse) int {
		return cmp.Or(a.Time.Add(a.bar).Compare(b.Time.Add(b.bar)), cmp.Compare(a.bar, b.bar))
	})
	var errs []error
	for _, i := range current {
		errs = append(errs, Impulse(ctx, d, start, &i.Signal))
	}
	return errors.Join(errs...)
}
