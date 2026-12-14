// Package watch replays supplied volume impulses and M1 bars without delivery.
package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

const idle = 90 * time.Minute

// ErrTickRequired asks the caller to supply the expiry tick before retrying the impulse.
var ErrTickRequired = errors.New("run the M1 tick before retrying the impulse at expiry")

// Impulse consumes a completed signal row in arrival order, including folded notifications.
func Impulse(ctx context.Context, d *sql.DB, now time.Time, s *alert.Signal) error {
	if s == nil || s.Kind != "volume-impulse" {
		return nil
	}
	duration, err := domain.GranularityDuration(s.Granularity)
	if err != nil || strings.TrimSpace(s.Instrument) == "" || s.Time.IsZero() || s.Time.Add(duration).After(now) {
		return errors.New("invalid or incomplete impulse")
	}
	at := db.TS(now)
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		var trigger int64
		err := tx.QueryRowContext(ctx, `INSERT INTO watch_triggers(instrument,granularity,bar_time,arrived_at)
			VALUES(?,?,?,?) ON CONFLICT(instrument,granularity,bar_time) DO NOTHING RETURNING id`,
			s.Instrument, s.Granularity, db.TS(s.Time), at).Scan(&trigger)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		// Only Tick can audit the final close and decide whether the feed pauses expiry.
		var due bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watches WHERE instrument=? AND state <> 'discarded'
			AND (hard_deadline<=? OR (state='open' AND held_back=0 AND deadline<=?)))`, s.Instrument, at, at).Scan(&due)
		if err != nil {
			return err
		}
		if due {
			return ErrTickRequired
		}
		var id int64
		deadline := db.TS(now.Add(idle))
		err = tx.QueryRowContext(ctx, `UPDATE watches SET deadline=min(?,hard_deadline)
			WHERE instrument=? AND state <> 'discarded' RETURNING id`, deadline, s.Instrument).Scan(&id)
		if err == sql.ErrNoRows {
			day := now.UTC().Truncate(24 * time.Hour)
			err = tx.QueryRowContext(ctx, `INSERT INTO watches(instrument,opened_at,deadline,hard_deadline,state)
				SELECT ?,?,?,?,'open' WHERE (SELECT count(*) FROM watches WHERE opened_at>=? AND opened_at<?) < 10
				RETURNING id`, s.Instrument, at, deadline, db.TS(now.Add(4*time.Hour)), db.TS(day), db.TS(day.Add(24*time.Hour))).Scan(&id)
			if err == sql.ErrNoRows {
				return nil
			}
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE watch_triggers SET watch_id=? WHERE id=?", id, trigger)
		return err
	})
}

// Tick takes the instrument's M1 window. Only bars closing after opening belong to this watch.
func Tick(ctx context.Context, d *sql.DB, now time.Time, instrument string, bars []indicator.Candle) error {
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		var w Watch
		err := tx.QueryRowContext(ctx, `SELECT id,opened_at,deadline,hard_deadline,state FROM watches
			WHERE instrument=? AND state <> 'discarded'`, instrument).Scan(&w.ID, &w.OpenedAt, &w.Deadline, &w.HardDeadline, &w.State)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		var newest time.Time
		for _, b := range bars {
			if b.Forming {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, b.Time)
			if err != nil {
				return err
			}
			closeAt := at.Add(time.Minute)
			if closeAt.After(now) || db.TS(closeAt) > w.HardDeadline {
				continue
			}
			if at.After(newest) {
				newest = at
			}
			if db.TS(closeAt) <= w.OpenedAt {
				continue
			}
			input, err := json.Marshal(b)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO watch_audit(watch_id,bar_time,candle,decision)
				VALUES(?,?,?,'observe') ON CONFLICT(watch_id,bar_time) DO NOTHING`, w.ID, db.TS(at), string(input))
			if err != nil {
				return err
			}
		}
		// As in monitor.holdBack, give the missing close one minute before declaring the feed stale.
		heldBack := false
		switch age := now.Sub(newest); {
		case db.TS(now) >= w.HardDeadline:
			w.State, w.Outcome = "discarded", "lifetime"
		case age >= 3*time.Minute:
			w.State = "waiting for data"
		case age >= 2*time.Minute:
			heldBack = true
		case db.TS(now) >= w.Deadline:
			w.State, w.Outcome = "discarded", "lifetime"
		default:
			w.State = "open"
		}
		_, err = tx.ExecContext(ctx, "UPDATE watches SET state=?, outcome=?, held_back=? WHERE id=?", w.State, w.Outcome, heldBack, w.ID)
		return err
	})
}
