package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// Enqueue adds one pending delivery row per enabled adapter inside the caller's transaction, so a rolled-back
// alert leaves no row. A repeated event adds no row. It never calls an adapter; the dispatcher sends the rows.
func Enqueue(ctx context.Context, tx *sql.Tx, ev Event) error {
	names, err := enabledAdapters(ctx, tx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_deliveries (alert_id, adapter, event) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, ev.ID(), n, string(body)); err != nil {
			return err
		}
	}
	return nil
}

// enabledAdapters reads the on flags in the caller's transaction. PUSHOVER_ENABLED is on for true and "1",
// the engine's isSettingOn rule; unset and a value that is not JSON are off.
func enabledAdapters(ctx context.Context, tx *sql.Tx) ([]string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'PUSHOVER_ENABLED'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var on any
	if err := json.Unmarshal([]byte(raw), &on); err != nil || (on != true && on != "1") {
		return nil, nil
	}
	return []string{PushoverName}, nil
}

// claimed is one leased delivery row.
type claimed struct {
	alertID, adapter string
	event            Event
	attempts         int
}

// claim leases the oldest due row of one of the named adapters: it counts the attempt and moves
// next_attempt_at 30 seconds past now, the lease. A dispatcher that dies mid-send leaves the row due again
// after the lease. The outer WHERE repeats the due guard, so a row another claimer leased first is not
// claimed again; the losing claimer gets nil and retries on its next tick. It returns nil when no row is
// due or names is empty. now is a parameter, so tests inject the clock.
func claim(ctx context.Context, d *sql.DB, now time.Time, names []string) (*claimed, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := []any{db.TS(now), db.TS(now.Add(30 * time.Second)), db.TS(time.Now())}
	marks := make([]string, len(names))
	for i, n := range names {
		args = append(args, n)
		marks[i] = "$" + strconv.Itoa(i+4)
	}
	var c claimed
	var event string
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE alert_deliveries SET attempts = attempts + 1, next_attempt_at = $2, updated_at = $3
			WHERE (alert_id, adapter) = (SELECT alert_id, adapter FROM alert_deliveries
				WHERE status = 'pending' AND next_attempt_at <= $1 AND adapter IN (`+strings.Join(marks, ",")+`)
				ORDER BY next_attempt_at, alert_id LIMIT 1)
			AND status = 'pending' AND next_attempt_at <= $1
			RETURNING alert_id, adapter, event, attempts`, args...).Scan(&c.alertID, &c.adapter, &event, &c.attempts)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(event), &c.event); err != nil {
		return nil, err
	}
	return &c, nil
}

// finish writes the outcome of one claim. The attempts fence makes it a no-op when the lease expired and
// another claim took the row; that is not an error. An empty lastErr keeps the stored one. The write ignores a
// shutdown cancel of ctx, bounded by 5 seconds, so a send that completed records its outcome and is not sent again.
func finish(ctx context.Context, d *sql.DB, c *claimed, status string, next time.Time, lastErr string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE alert_deliveries SET status = $4, next_attempt_at = $5, last_error = COALESCE(NULLIF($6, ''), last_error), updated_at = $7
			WHERE alert_id = $1 AND adapter = $2 AND attempts = $3 AND status = 'pending'`, c.alertID, c.adapter, c.attempts, status, db.TS(next), lastErr, db.TS(time.Now()))
		return err
	})
}

// Delivery is the outcome of one alert at one adapter. LastError is "" when no attempt failed.
type Delivery struct {
	Adapter   string `json:"adapter"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"lastError"`
}

// Deliveries returns the rows of one alert, sorted by adapter. An unknown alert gives none.
func Deliveries(ctx context.Context, d *sql.DB, alertID string) ([]Delivery, error) {
	rows, err := d.QueryContext(ctx, `SELECT adapter, status, attempts, COALESCE(last_error, '') FROM alert_deliveries
		WHERE alert_id = $1 ORDER BY adapter`, alertID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var x Delivery
		if err := rows.Scan(&x.Adapter, &x.Status, &x.Attempts, &x.LastError); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
