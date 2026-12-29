// Package rules stores the operator's alert rules, evaluates them in a cycle hook, stores their fires and queues
// their messages for the alert dispatcher. It makes no model call and does not trade.
package rules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const (
	maxPerInstrument = 10
	maxTotal         = 50
	maxAhead         = 30 * 24 * time.Hour
)

var (
	ErrNotFound = errors.New("unknown rule")
	ErrInvalid  = errors.New("invalid rule")
	ErrLimit    = errors.New("rule limit reached")
)

// MutedByCopilot is the stored reason of a rule that the copilot muted. The next real switch clears it.
const MutedByCopilot = "muted by the copilot"

// Rule is a stored rule as the operator reads it. State is active, muted, expired or fired.
type Rule struct {
	ID int64 `json:"id"`
	domain.Rule
	Muted          bool   `json:"muted"`
	MutedByCopilot bool   `json:"mutedByCopilot,omitempty"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	LastFire       *Fire  `json:"lastFire"`
}

// Fire is one stored fire. Delivery is the status of its delivery row, "" without one.
type Fire struct {
	BarTime  time.Time `json:"barTime"`
	Close    float64   `json:"close"`
	Delivery string    `json:"delivery"`
}

// Store reads Now inside the write transaction. A write that waited for the lock then never sets evaluated_to before
// a bar that closed during the wait.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

// List returns every rule in id order.
func (s Store) List(ctx context.Context) ([]Rule, error) {
	out, err := s.Read(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	for _, r := range out { // after the rows, so one List call holds one connection at a time
		if r.LastFire == nil {
			continue
		}
		ds, err := alert.Deliveries(ctx, s.DB, fireEvent(r.ID, r.Rule, r.LastFire.BarTime).ID())
		if err != nil {
			return nil, err
		}
		if len(ds) > 0 { // Pushover is the only adapter
			r.LastFire.Delivery = ds[0].Status
		}
	}
	return out, nil
}

// Read is List without the deliveries. q is the database or the transaction of the caller.
func (s Store) Read(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) ([]Rule, error) {
	cfg, err := settings.Load(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT r.id, r.version, r.instrument, r.timeframe, r.conditions, r.cooldown_bars,
		r.mode, r.expires_at, r.muted, r.reason, f.bar_time, f.close
		FROM alert_rules r LEFT JOIN alert_rule_fires f ON f.rule_id = r.id
			AND f.bar_time = (SELECT max(bar_time) FROM alert_rule_fires WHERE rule_id = r.id)
		ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.Now()
	out := []Rule{}
	for rows.Next() {
		var r Rule
		var conditions []byte
		var firedAt sql.NullTime
		var price sql.NullFloat64
		if err := rows.Scan(&r.ID, &r.Version, &r.Instrument, &r.Timeframe, &conditions, &r.CooldownBars,
			&r.Mode, &r.ExpiresAt, &r.Muted, &r.Reason, &firedAt, &price); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(conditions, &r.Conditions); err != nil {
			return nil, fmt.Errorf("rule %d conditions: %w", r.ID, err)
		}
		switch {
		case r.Reason == fired:
			r.State, r.Reason = fired, ""
		case !r.ExpiresAt.After(now):
			r.State = "expired"
		case r.Muted:
			r.State = "muted"
		default:
			r.State = "active"
		}
		r.MutedByCopilot = r.Reason == MutedByCopilot // before the next lines replace the reason
		if !slices.Contains(scheduler.Watched(cfg.Values, r.Timeframe), r.Instrument) {
			r.Reason = "pair not watched"
		}
		if firedAt.Valid {
			r.LastFire = &Fire{BarTime: firedAt.Time, Close: price.Float64}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Create stores r and returns its id.
func (s Store) Create(ctx context.Context, r domain.Rule) (id int64, err error) {
	err = db.Write(ctx, s.DB, func(tx *sql.Tx) error {
		id, err = s.CreateTx(ctx, tx, r)
		return err
	})
	return id, err
}

// CreateTx is Create in the transaction of the caller.
func (s Store) CreateTx(ctx context.Context, tx *sql.Tx, r domain.Rule) (id int64, err error) {
	now := s.Now()
	conditions, err := encode(r, now)
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO alert_rules
		(version, instrument, timeframe, conditions, cooldown_bars, mode, expires_at, evaluated_to)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, r.Version, r.Instrument, r.Timeframe, conditions,
		r.CooldownBars, r.Mode, db.TS(r.ExpiresAt), db.TS(now)).Scan(&id); err != nil {
		return 0, err
	}
	return id, checkLimits(ctx, tx, now, r.Instrument)
}

// Replace stores the conditions, cooldown, mode and expiry of r in rule id. The muted flag and the mark of the copilot stay.
func (s Store) Replace(ctx context.Context, id int64, r domain.Rule) error {
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.ReplaceTx(ctx, tx, id, r) })
}

// ReplaceTx is Replace in the transaction of the caller.
func (s Store) ReplaceTx(ctx context.Context, tx *sql.Tx, id int64, r domain.Rule) error {
	var instrument, timeframe string
	err := tx.QueryRowContext(ctx, `SELECT instrument, timeframe FROM alert_rules WHERE id = ?`, id).Scan(&instrument, &timeframe)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	now := s.Now()
	conditions, err := encode(r, now)
	if err != nil {
		return err
	}
	if r.Instrument != instrument {
		return fmt.Errorf("%w: instrument: is %s and cannot change, create a new rule", ErrInvalid, instrument)
	}
	if r.Timeframe != timeframe {
		return fmt.Errorf("%w: timeframe: is %s and cannot change, create a new rule", ErrInvalid, timeframe)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET version = ?, conditions = ?, cooldown_bars = ?, mode = ?,
		expires_at = ?, evaluated_to = ?, reason = CASE reason WHEN ? THEN reason ELSE '' END WHERE id = ?`, r.Version, conditions,
		r.CooldownBars, r.Mode, db.TS(r.ExpiresAt), db.TS(now), MutedByCopilot, id); err != nil {
		return err
	}
	return checkLimits(ctx, tx, now, instrument)
}

// SetMuted mutes or unmutes rule id. Repeating the stored value changes nothing, so it skips no bar. A fired rule stays
// fired.
func (s Store) SetMuted(ctx context.Context, id int64, muted bool) error {
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.SetMutedTx(ctx, tx, id, muted, "") })
}

// SetMutedTx is SetMuted in the transaction of the caller. reason is "" or, for a mute by the copilot, MutedByCopilot.
func (s Store) SetMutedTx(ctx context.Context, tx *sql.Tx, id int64, muted bool, reason string) error {
	var instrument string
	var was bool
	err := tx.QueryRowContext(ctx, `SELECT instrument, muted FROM alert_rules WHERE id = ?`, id).Scan(&instrument, &was)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil || was == muted {
		return err
	}
	now := s.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET muted = ?, evaluated_to = ?,
		reason = CASE reason WHEN ? THEN reason ELSE ? END WHERE id = ?`, muted, db.TS(now), fired, reason, id); err != nil {
		return err
	}
	if muted {
		return nil
	}
	return checkLimits(ctx, tx, now, instrument)
}

// Delete removes rule id and its fires.
func (s Store) Delete(ctx context.Context, id int64) error {
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.DeleteTx(ctx, tx, id) })
}

// DeleteTx is Delete in the transaction of the caller.
func (s Store) DeleteTx(ctx context.Context, tx *sql.Tx, id int64) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// encode validates r at now and returns its conditions as JSON text.
func encode(r domain.Rule, now time.Time) (string, error) {
	if err := r.Check(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !r.ExpiresAt.After(now) {
		return "", fmt.Errorf("%w: expiresAt: must be in the future", ErrInvalid)
	}
	if r.ExpiresAt.After(now.Add(maxAhead)) {
		return "", fmt.Errorf("%w: expiresAt: must be at most 30 days ahead", ErrInvalid)
	}
	b, err := json.Marshal(r.Conditions)
	return string(b), err
}

// checkLimits runs after the write in the same transaction, so a refusal rolls the write back.
func checkLimits(ctx context.Context, tx *sql.Tx, now time.Time, instrument string) error {
	var total, same int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE instrument = ?) FROM alert_rules
		WHERE NOT muted AND expires_at > ?`, instrument, db.TS(now)).Scan(&total, &same); err != nil {
		return err
	}
	if same > maxPerInstrument {
		return fmt.Errorf("%w: at most %d active rules for %s", ErrLimit, maxPerInstrument, instrument)
	}
	if total > maxTotal {
		return fmt.Errorf("%w: at most %d active rules in total", ErrLimit, maxTotal)
	}
	return nil
}
