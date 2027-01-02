package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/say"
)

var (
	// ErrNoPause is a resume of an ID that names no pause.
	ErrNoPause = errors.New("ledger: unknown pause")
	// ErrPauseEnded is a resume of a pause that a balance reset ended, or of an old pause while a newer one is active.
	ErrPauseEnded = errors.New("ledger: not the current pause")
)

// Pause is the active pause of one bot. ID is its journal row.
type Pause struct {
	ID              int64     `json:"id"`
	At              time.Time `json:"at"`
	Reason          string    `json:"reason"`
	Loss            float64   `json:"loss"`
	Limit           float64   `json:"limit"`
	StartingBalance float64   `json:"startingBalance"`
}

type bookReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Pauses returns the active pauses by combo, "<instrument>|<granularity>". A pause is active while no later resume of
// the combo and no later balance reset is in the journal.
func Pauses(ctx context.Context, q bookReader) (map[string]*Pause, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.context->>'instrument', p.context->>'granularity', p.id, p.at, p.reason,
		p.context->>'loss', p.context->>'limit', p.context->>'startingBalance' FROM ledger_journal p
		WHERE p.action='pause' AND NOT EXISTS (SELECT 1 FROM ledger_journal e WHERE e.id>p.id AND (
			e.action='reset' AND e.reason='balance' OR e.action='resume'
			AND e.context->>'instrument'=p.context->>'instrument' AND e.context->>'granularity'=p.context->>'granularity'))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Pause{}
	for rows.Next() {
		var instrument, granularity string
		var p Pause
		if err := rows.Scan(&instrument, &granularity, &p.ID, &p.At, &p.Reason, &p.Loss, &p.Limit, &p.StartingBalance); err != nil {
			return nil, err
		}
		out[instrument+"|"+granularity] = &p
	}
	return out, rows.Err()
}

// closedLoss is the distance from the highest sum of the realized results of the combo, at least 0, to the current sum.
// The sum follows the booking order and starts after the newest balance reset or resume of the combo.
func closedLoss(ctx context.Context, tx *sql.Tx, instrument, granularity string) (float64, error) {
	var through int64
	err := tx.QueryRowContext(ctx, `SELECT context->>'throughTradeId' FROM ledger_journal
		WHERE action='reset' AND reason='balance' OR action='resume' AND context->>'instrument'=? AND context->>'granularity'=?
		ORDER BY id DESC LIMIT 1`, instrument, granularity).Scan(&through)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("start of the closed trades of %s %s: %w", instrument, granularity, err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT realized FROM ledger_trades WHERE instrument=? AND granularity=? AND id>? ORDER BY id`,
		instrument, granularity, through)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var sum, highest float64
	for rows.Next() {
		var realized float64
		if err := rows.Scan(&realized); err != nil {
			return 0, err
		}
		sum += realized
		highest = max(highest, sum)
	}
	return highest - sum, rows.Err()
}

// checkPause pauses the combo of event when its closed trades lost more than its share of the account drawdown,
// drawdownPct / maxPositions percent of the starting balance. Without a position cap there is no limit.
func checkPause(ctx context.Context, tx *sql.Tx, key string, at time.Time, event alert.Event, drawdownPct float64, maxPositions int) error {
	if maxPositions <= 0 {
		return nil
	}
	active, err := Pauses(ctx, tx)
	if err != nil || active[event.Instrument+"|"+event.Timeframe] != nil {
		return err
	}
	loss, err := closedLoss(ctx, tx, event.Instrument, event.Timeframe)
	if err != nil {
		return err
	}
	var start float64
	if err := tx.QueryRowContext(ctx, `SELECT starting_balance FROM ledger_account WHERE id=1`).Scan(&start); err != nil {
		return err
	}
	limit := start * drawdownPct / 100 / float64(maxPositions)
	if loss <= limit {
		return nil
	}
	reason := fmt.Sprintf("closed trades lost %.2f, limit %.2f", loss, limit)
	if err := journal(ctx, tx, at, "pause", nil, reason, key, map[string]any{"instrument": event.Instrument,
		"granularity": event.Timeframe, "loss": loss, "limit": limit, "startingBalance": start}); err != nil {
		return err
	}
	event.Kind = "pause"
	event.Message = say.Format(event.Language, "%s %s paused: closed trades lost %.2f, limit %.2f. Open positions keep their stop and target.",
		event.Instrument, event.Timeframe, loss, limit)
	event.DeepLink = consoleLink(ctx, tx, "/settings#bots")
	return alert.Enqueue(ctx, tx, event)
}

// languageIn reads the stored language without failing an operation on an unreadable settings row.
func languageIn(ctx context.Context, tx *sql.Tx) string {
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='language'").Scan(&raw); err != nil {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return say.Language(map[string]any{"language": v})
}

// consoleLink links a console page through the stored consoleUrl. A missing or unreadable value gives the default
// address, because an error here would roll back the pause or the stop.
func consoleLink(ctx context.Context, tx *sql.Tx, path string) string {
	var raw []byte
	var base string
	_ = tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='consoleUrl'").Scan(&raw)
	_ = json.Unmarshal(raw, &base)
	return alert.PageLink(base, path)
}

// ResumePause ends the pause with this journal ID, and the sum of its bot starts again at 0. A repeated resume writes
// nothing. It returns ErrNoPause or ErrPauseEnded when there is nothing to resume.
func ResumePause(ctx context.Context, d *sql.DB, id int64, at time.Time) error {
	if at.IsZero() {
		return errNoTime
	}
	var instrument, granularity string
	err := d.QueryRowContext(ctx, `SELECT context->>'instrument', context->>'granularity' FROM ledger_journal
		WHERE id=? AND action='pause'`, id).Scan(&instrument, &granularity)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoPause
	} else if err != nil {
		return err
	}
	combo := instrument + "|" + granularity
	active, err := Pauses(ctx, d)
	if err != nil {
		return err
	}
	// A stored key replays without the body below, so a newer pause is refused here.
	if p := active[combo]; p != nil && p.ID != id {
		return ErrPauseEnded
	}
	key := fmt.Sprintf("operator:resume:%d", id)
	_, err = run(ctx, d, "resume", key, nil, func(tx *sql.Tx, _ bool) (*int64, error) {
		active, err := Pauses(ctx, tx)
		if err != nil {
			return nil, err
		}
		if p := active[combo]; p == nil || p.ID != id {
			return nil, ErrPauseEnded
		}
		var through int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM ledger_trades`).Scan(&through); err != nil {
			return nil, err
		}
		return nil, journal(ctx, tx, at, "resume", nil, "operator", key, map[string]any{
			"instrument": instrument, "granularity": granularity, "throughTradeId": through})
	})
	return err
}
