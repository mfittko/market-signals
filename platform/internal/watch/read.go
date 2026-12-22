package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

const listed = 20 // two days at the daily limit of openings

type Watch struct {
	ID           int64     `json:"id"`
	Instrument   string    `json:"instrument"`
	OpenedAt     string    `json:"openedAt"`
	Deadline     string    `json:"deadline"`
	HardDeadline string    `json:"hardDeadline"`
	State        string    `json:"state"`
	Outcome      string    `json:"outcome"`
	Triggers     []Trigger `json:"triggers"`
	Events       []Event   `json:"events"`
}

type Trigger struct {
	Granularity string `json:"granularity"`
	BarTime     string `json:"barTime"`
	Signal      string `json:"signal"`
	ArrivedAt   string `json:"arrivedAt"`
}

type Entry struct {
	indicator.Candle
	Decision string `json:"decision"`
	Inputs   Inputs `json:"inputs"`
}

// Event is an update, a conclusion or a silent end. Text is its message, "" for a silent end. Delivery is the status of
// its delivery row, "" without one.
type Event struct {
	Entry
	Text     string `json:"text"`
	Delivery string `json:"delivery"`
}

// List returns the newest watches in opening order, with their triggers in arrival order and their events in bar order.
func List(ctx context.Context, d *sql.DB) ([]Watch, error) {
	rows, err := d.QueryContext(ctx, `SELECT w.id,w.instrument,w.opened_at,w.deadline,w.hard_deadline,w.state,w.outcome,
		t.granularity,t.bar_time,t.signal,t.arrived_at FROM watches w JOIN watch_triggers t ON t.watch_id=w.id
		WHERE w.id IN (SELECT id FROM watches ORDER BY id DESC LIMIT ?) ORDER BY w.id,t.id`, listed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Watch{}
	for rows.Next() {
		w := Watch{Events: []Event{}}
		var t Trigger
		if err := rows.Scan(&w.ID, &w.Instrument, &w.OpenedAt, &w.Deadline, &w.HardDeadline, &w.State, &w.Outcome,
			&t.Granularity, &t.BarTime, &t.Signal, &t.ArrivedAt); err != nil {
			return nil, err
		}
		if len(result) == 0 || result[len(result)-1].ID != w.ID {
			result = append(result, w)
		}
		last := &result[len(result)-1]
		last.Triggers = append(last.Triggers, t)
	}
	if err := rows.Err(); err != nil || len(result) == 0 {
		return result, err
	}
	return result, addEvents(ctx, d, result)
}

// addEvents reads the events of ws, which is in id order and not empty.
func addEvents(ctx context.Context, d *sql.DB, ws []Watch) error {
	rows, err := d.QueryContext(ctx, `SELECT watch_id,candle,decision,inputs FROM watch_audit
		WHERE watch_id BETWEEN ? AND ? AND decision<>'observe' ORDER BY watch_id,bar_time`, ws[0].ID, ws[len(ws)-1].ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	byID := map[int64]*Watch{}
	for i := range ws {
		byID[ws[i].ID] = &ws[i]
	}
	for rows.Next() {
		var id int64
		e, err := scanEntry(rows, &id)
		if err != nil {
			return err
		}
		if w := byID[id]; w != nil {
			w.Events = append(w.Events, Event{Entry: e, Text: Message(*w, e)})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range ws { // after the rows, so one List call holds one connection at a time
		for i := range w.Events {
			e := &w.Events[i]
			if e.Text == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, e.Time)
			if err != nil {
				return err
			}
			ds, err := alert.Deliveries(ctx, d, alertEvent(w, at).ID())
			if err != nil {
				return err
			}
			if len(ds) > 0 { // Pushover is the only adapter
				e.Delivery = ds[0].Status
			}
		}
	}
	return nil
}

// Audit returns the decided M1 bars of a single watch in bar order, with the inputs of each decision.
func Audit(ctx context.Context, d *sql.DB, id int64) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, "SELECT candle,decision,inputs FROM watch_audit WHERE watch_id=? ORDER BY bar_time", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Entry{}
	for rows.Next() {
		entry, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// scanEntry reads the columns candle, decision and inputs, after the columns of before.
func scanEntry(rows *sql.Rows, before ...any) (e Entry, err error) {
	var candle, inputs []byte
	if err = rows.Scan(append(before, &candle, &e.Decision, &inputs)...); err != nil {
		return
	}
	if err = json.Unmarshal(candle, &e.Candle); err != nil {
		return
	}
	err = json.Unmarshal(inputs, &e.Inputs)
	return
}
