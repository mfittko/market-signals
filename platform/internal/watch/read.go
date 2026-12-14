package watch

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/mfittko/market-signals/platform/internal/indicator"
)

type Watch struct {
	ID           int64     `json:"id"`
	Instrument   string    `json:"instrument"`
	OpenedAt     string    `json:"openedAt"`
	Deadline     string    `json:"deadline"`
	HardDeadline string    `json:"hardDeadline"`
	State        string    `json:"state"`
	Outcome      string    `json:"outcome"`
	Triggers     []Trigger `json:"triggers"`
}

type Trigger struct {
	Granularity string `json:"granularity"`
	BarTime     string `json:"barTime"`
	ArrivedAt   string `json:"arrivedAt"`
}

type Entry struct {
	indicator.Candle
	Decision string `json:"decision"`
}

// List returns watches in opening order with their triggers in arrival order.
func List(ctx context.Context, d *sql.DB) ([]Watch, error) {
	rows, err := d.QueryContext(ctx, `SELECT w.id,w.instrument,w.opened_at,w.deadline,w.hard_deadline,w.state,w.outcome,
		t.granularity,t.bar_time,t.arrived_at FROM watches w JOIN watch_triggers t ON t.watch_id=w.id ORDER BY w.id,t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Watch{}
	for rows.Next() {
		var w Watch
		var t Trigger
		if err := rows.Scan(&w.ID, &w.Instrument, &w.OpenedAt, &w.Deadline, &w.HardDeadline, &w.State, &w.Outcome,
			&t.Granularity, &t.BarTime, &t.ArrivedAt); err != nil {
			return nil, err
		}
		if len(result) == 0 || result[len(result)-1].ID != w.ID {
			result = append(result, w)
		}
		last := &result[len(result)-1]
		last.Triggers = append(last.Triggers, t)
	}
	return result, rows.Err()
}

// Audit returns the completed M1 inputs for a single watch in bar order.
func Audit(ctx context.Context, d *sql.DB, id int64) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, "SELECT candle,decision FROM watch_audit WHERE watch_id=? ORDER BY bar_time", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Entry{}
	for rows.Next() {
		var input []byte
		var entry Entry
		if err := rows.Scan(&input, &entry.Decision); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(input, &entry.Candle); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}
