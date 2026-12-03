package alert

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Enqueue adds one pending delivery row per enabled adapter inside the caller's transaction, so a rolled-back
// alert leaves no row. A repeated event adds no row. It never calls an adapter; the dispatcher sends the rows.
func Enqueue(ctx context.Context, tx pgx.Tx, ev Event) error {
	names, err := enabledAdapters(ctx, tx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, err := tx.Exec(ctx, `INSERT INTO alert_deliveries (alert_id, adapter, event) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, ev.ID(), n, body); err != nil {
			return err
		}
	}
	return nil
}

// enabledAdapters reads the on flags in the caller's transaction. PUSHOVER_ENABLED is on for true and "1",
// the engine's isSettingOn rule; unset is off.
func enabledAdapters(ctx context.Context, tx pgx.Tx) ([]string, error) {
	var on any
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'PUSHOVER_ENABLED'`).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && on != true && on != "1") {
		return nil, nil
	}
	if err != nil {
		return nil, err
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
// after the lease. SKIP LOCKED makes concurrent claimers take different rows. It returns nil when no row is
// due. now is a parameter, so tests inject the clock.
func claim(ctx context.Context, pool *pgxpool.Pool, now time.Time, names []string) (*claimed, error) {
	var c claimed
	err := pool.QueryRow(ctx, `UPDATE alert_deliveries d SET attempts = d.attempts + 1, next_attempt_at = $1::timestamptz + interval '30 seconds', updated_at = now()
		FROM (SELECT alert_id, adapter FROM alert_deliveries
			WHERE status = 'pending' AND next_attempt_at <= $1 AND adapter = ANY($2)
			ORDER BY next_attempt_at, alert_id LIMIT 1 FOR UPDATE SKIP LOCKED) c
		WHERE d.alert_id = c.alert_id AND d.adapter = c.adapter
		RETURNING d.alert_id, d.adapter, d.event, d.attempts`, now, names).Scan(&c.alertID, &c.adapter, &c.event, &c.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// finish writes the outcome of one claim. The attempts fence makes it a no-op when the lease expired and
// another claim took the row; that is not an error. An empty lastErr keeps the stored one. The write ignores a
// shutdown cancel of ctx, bounded by 5 seconds, so a send that completed records its outcome and is not sent again.
func finish(ctx context.Context, pool *pgxpool.Pool, c *claimed, status string, next time.Time, lastErr string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := pool.Exec(ctx, `UPDATE alert_deliveries SET status = $4, next_attempt_at = $5, last_error = COALESCE(NULLIF($6, ''), last_error), updated_at = now()
		WHERE alert_id = $1 AND adapter = $2 AND attempts = $3 AND status = 'pending'`, c.alertID, c.adapter, c.attempts, status, next, lastErr)
	return err
}

// Delivery is the outcome of one alert at one adapter. LastError is "" when no attempt failed.
type Delivery struct {
	Adapter   string `json:"adapter"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"lastError"`
}

// Deliveries returns the rows of one alert, sorted by adapter. An unknown alert gives none.
func Deliveries(ctx context.Context, pool *pgxpool.Pool, alertID string) ([]Delivery, error) {
	rows, err := pool.Query(ctx, `SELECT adapter, status, attempts, COALESCE(last_error, '') FROM alert_deliveries
		WHERE alert_id = $1 ORDER BY adapter`, alertID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Delivery])
}
