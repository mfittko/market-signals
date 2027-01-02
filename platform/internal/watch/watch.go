// Package watch decides how a move continued after a volume impulse. Its cycle hook feeds it the stored impulses and M1
// bars. It stores each decision and queues the message of an update or a conclusion with it.
package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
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
	if err != nil || strings.TrimSpace(s.Instrument) == "" || s.Time.IsZero() || s.Time.Add(duration).After(now) ||
		(s.Signal != "buy" && s.Signal != "sell") {
		return errors.New("invalid or incomplete impulse")
	}
	at := db.TS(now)
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		var trigger int64
		err := tx.QueryRowContext(ctx, `INSERT INTO watch_triggers(instrument,granularity,bar_time,signal,arrived_at)
			VALUES(?,?,?,?,?) ON CONFLICT(instrument,granularity,bar_time) DO NOTHING RETURNING id`,
			s.Instrument, s.Granularity, db.TS(s.Time), s.Signal, at).Scan(&trigger)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		// Only Tick can audit the final close and decide whether the feed pauses expiry.
		var due bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watches WHERE instrument=? AND state IN ('open','waiting for data')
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
			WHERE instrument=? AND state IN ('open','waiting for data') RETURNING id`, deadline, s.Instrument).Scan(&id)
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

// Tick decides each newly completed M1 bar that closes after the opening, and queues the message of a decision in the
// transaction that stores it. bars is in time order. A late tick needs marketdata.SignalWindow bars through its oldest
// undecided bar to see the same window as a punctual one. The signals of the bars must be stored first, because a flip
// that was sent, or that passed the filter while its pair was muted, changes the judged alert.
func Tick(ctx context.Context, d *sql.DB, now time.Time, instrument string, bars []indicator.Candle) error {
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		w, p, decided, err := active(ctx, tx, instrument)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		flips, err := counterFlips(ctx, tx, instrument, p)
		if err != nil {
			return err
		}
		var closed []indicator.Candle
		var times []time.Time
		for _, b := range bars {
			if b.Forming {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, b.Time)
			if err != nil {
				return err
			}
			if n := len(times); n > 0 && !at.After(times[n-1]) {
				return errors.New("M1 bars are not in time order")
			}
			closeAt := at.Add(time.Minute)
			if closeAt.After(now) || db.TS(closeAt) > w.HardDeadline {
				continue
			}
			closed, times = append(closed, b), append(times, at)
		}
		for i, at := range times {
			closeAt := at.Add(time.Minute)
			if !closeAt.After(p.openedAt) || db.TS(at) <= decided {
				continue
			}
			judged := p.opening
			for _, f := range flips {
				if !f.BarTime.After(at) {
					judged = f
				}
			}
			from := max(0, i+1-marketdata.SignalWindow)
			decision, in, err := decide(closed[from:i+1], times[from:i+1], p, judged)
			if err != nil {
				return err
			}
			if err := record(ctx, tx, w, at, Entry{Candle: closed[i], Decision: decision, Inputs: in}); err != nil {
				return err
			}
			switch decision {
			case "confirmed", "pullback":
				if decision == "confirmed" {
					p.confirmed++
				} else {
					p.pullbacks++
				}
				w.Deadline = max(w.Deadline, min(db.TS(closeAt.Add(idle)), w.HardDeadline))
			case "reversal", "exhausted":
				w.State, w.Outcome = "concluded", decision
			case "retraced", "unconfirmed":
				w.State, w.Outcome = "discarded", decision
			}
			if w.Outcome == "" && w.Deadline <= db.TS(closeAt) {
				w.State, w.Outcome = "discarded", "lifetime"
			}
			if w.Outcome != "" {
				break
			}
		}
		var newest time.Time
		if len(times) > 0 {
			newest = times[len(times)-1]
		}
		// As in monitor.holdBack, give the missing close one minute before declaring the feed stale.
		heldBack := false
		switch age := now.Sub(newest); {
		case w.Outcome != "": // a decided bar ended the watch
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
		_, err = tx.ExecContext(ctx, "UPDATE watches SET deadline=?, state=?, outcome=?, held_back=? WHERE id=?",
			w.Deadline, w.State, w.Outcome, heldBack, w.ID)
		return err
	})
}

// active loads the instrument's active watch with only its opening trigger, its progress and the time of its newest
// decided bar, "" when it has none.
func active(ctx context.Context, tx *sql.Tx, instrument string) (w Watch, p progress, decided string, err error) {
	w.Instrument, p.opening.Kind = instrument, "volume-impulse"
	var barTime string
	err = tx.QueryRowContext(ctx, `SELECT w.id,w.opened_at,w.deadline,w.hard_deadline,w.state,t.granularity,t.bar_time,t.signal,
		(SELECT coalesce(max(bar_time),'') FROM watch_audit WHERE watch_id=w.id),
		(SELECT count(*) FROM watch_audit WHERE watch_id=w.id AND decision='confirmed'),
		(SELECT count(*) FROM watch_audit WHERE watch_id=w.id AND decision='pullback')
		FROM watches w JOIN watch_triggers t ON t.watch_id=w.id
		WHERE w.instrument=? AND w.state IN ('open','waiting for data') ORDER BY t.id LIMIT 1`, instrument).
		Scan(&w.ID, &w.OpenedAt, &w.Deadline, &w.HardDeadline, &w.State, &p.opening.Granularity, &barTime, &p.opening.Signal,
			&decided, &p.confirmed, &p.pullbacks)
	if err != nil {
		return
	}
	w.Triggers = []Trigger{{Granularity: p.opening.Granularity, BarTime: barTime, Signal: p.opening.Signal}}
	if p.opening.BarTime, err = time.Parse(time.RFC3339Nano, barTime); err != nil {
		return
	}
	p.openedAt, err = time.Parse(time.RFC3339Nano, w.OpenedAt)
	return
}

// counterFlips returns the M1 flips against the watch direction that close after the opening, oldest first. A flip counts
// when it was sent or passed the filter, so a muted pair does not change the watch.
func counterFlips(ctx context.Context, tx *sql.Tx, instrument string, p progress) ([]Alert, error) {
	rows, err := tx.QueryContext(ctx, `SELECT granularity,time,kind,signal FROM signals
		WHERE instrument=? AND granularity='M1' AND kind='supertrend-flip' AND (notified=1 OR verdict IN ('alert','unfiltered')) AND signal<>? AND time>? ORDER BY time`,
		instrument, p.opening.Signal, db.TS(p.openedAt.Add(-time.Minute)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var flips []Alert
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.Granularity, &a.BarTime, &a.Kind, &a.Signal); err != nil {
			return nil, err
		}
		flips = append(flips, a)
	}
	return flips, rows.Err()
}

// record stores the decision of the bar at and queues its text. A no-trade reason of the bar
// keeps the message back and is stored with the inputs.
func record(ctx context.Context, tx *sql.Tx, w Watch, at time.Time, e Entry) error {
	if Message(w, e) == "" {
		return store(ctx, tx, w.ID, at, e)
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return err
	}
	cs, err := marketdata.Through(ctx, tx, w.Instrument, "M1", at, marketdata.SignalWindow) // bars holds no spread
	if err != nil {
		return err
	}
	e.Inputs.Muted = marketdata.NoTradeReason(cfg.Values, w.Instrument, "M1", at, cs)
	if err := store(ctx, tx, w.ID, at, e); err != nil {
		return err
	}
	if e.Inputs.Muted != "" {
		return nil
	}
	lang := say.Language(cfg.Values)
	base, _ := cfg.Values["consoleUrl"].(string)
	ev := alertEvent(w, at)
	ev.Message, ev.DeepLink, ev.Language = Message(w, e, lang), alert.DeepLink(base, w.Instrument, "M1", at, ""), lang
	return alert.Enqueue(ctx, tx, ev)
}

// alertEvent holds the fields that identify the message of the bar at.
func alertEvent(w Watch, at time.Time) alert.Event {
	return alert.Event{Kind: fmt.Sprintf("watch-%d", w.ID), Instrument: w.Instrument, Timeframe: "M1", BarTime: at}
}

func store(ctx context.Context, tx *sql.Tx, id int64, at time.Time, e Entry) error {
	candle, err := json.Marshal(e.Candle)
	if err != nil {
		return err
	}
	inputs, err := json.Marshal(e.Inputs)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_audit(watch_id,bar_time,candle,decision,inputs) VALUES(?,?,?,?,?)`,
		id, db.TS(at), string(candle), e.Decision, string(inputs))
	return err
}
