package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
)

type MirrorReport struct {
	Source   int `json:"source"`
	Inserted int `json:"inserted"`
	Updated  int `json:"updated"`
	Skipped  int `json:"skipped"`
}

// Mirror reads a committed engine snapshot. The engine wins for memory:<id>
// keys, including edits and archives. Local keys are outside that namespace.
func Mirror(ctx context.Context, d *sql.DB, path string) (MirrorReport, error) {
	src, cleanup, err := legacy.OpenCopy(path)
	if err != nil {
		return MirrorReport{}, err
	}
	defer cleanup()
	rows, err := src.QueryContext(ctx, `SELECT id,content,weight,source,archived,created_at,updated_at FROM memories ORDER BY id`)
	if err != nil {
		return MirrorReport{}, err
	}
	defer rows.Close()
	var report MirrorReport
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		var previous int64
		for rows.Next() {
			var m Saved
			var archived int
			var created, updated string
			if err := rows.Scan(&m.ID, &m.Content, &m.Weight, &m.Source, &archived, &created, &updated); err != nil {
				return err
			}
			if m.ID <= previous || (archived != 0 && archived != 1) {
				return fmt.Errorf("invalid memory id or archive flag for %d", m.ID)
			}
			previous = m.ID
			if err := validate(&m); err != nil {
				return fmt.Errorf("memory %d: %w", m.ID, err)
			}
			ct, err := legacy.ParseTime(created)
			if err != nil {
				return err
			}
			ut, err := legacy.ParseTime(updated)
			if err != nil {
				return err
			}
			key := fmt.Sprintf("memory:%d", m.ID)
			args := []any{key, m.Content, m.Weight, m.Source, archived, db.TS(ct), db.TS(ut)}
			var same bool
			err = tx.QueryRowContext(ctx, `SELECT content=$2 AND weight=$3 AND source=$4 AND archived=$5
				AND created_at=$6 AND updated_at=$7 FROM standing_rules WHERE source_key=$1`, args...).Scan(&same)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				_, err = tx.ExecContext(ctx, `INSERT INTO standing_rules(source_key,content,weight,source,archived,created_at,updated_at)
					VALUES($1,$2,$3,$4,$5,$6,$7)`, args...)
				report.Inserted++
			case err != nil:
				return err
			case same:
				report.Skipped++
			default:
				_, err = tx.ExecContext(ctx, `UPDATE standing_rules SET content=$2,weight=$3,source=$4,archived=$5,
					created_at=$6,updated_at=$7 WHERE source_key=$1`, args...)
				report.Updated++
			}
			if err != nil {
				return err
			}
			report.Source++
		}
		return rows.Err()
	})
	if err != nil {
		return MirrorReport{}, err
	}
	return report, nil
}
