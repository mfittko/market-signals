package news

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// Store inserts the items for instrument with one fetched_at. An item without url or title is skipped, and a stored
// (instrument, url) keeps its first row. It returns the number of rows added.
func Store(ctx context.Context, d *sql.DB, instrument string, items []Item, now time.Time) (int, error) {
	added := 0
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO news (instrument, source, title, time, summary, url, tone, themes, escalation, fetched_at, provider)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (instrument, url) DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, it := range items {
			if it.URL == "" || it.Title == "" {
				continue
			}
			var tm, summary, themes any
			if !it.Time.IsZero() {
				tm = db.TS(it.Time)
			}
			if it.Summary != "" {
				summary = it.Summary
			}
			if it.Themes != nil {
				b, _ := json.Marshal(it.Themes) // a []string always marshals
				themes = string(b)
			}
			escalation := 0
			if it.Escalation {
				escalation = 1
			}
			res, err := stmt.ExecContext(ctx, instrument, it.Source, it.Title, tm, summary, it.URL, it.Tone, themes, escalation, db.TS(now), it.Source)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			added += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}
