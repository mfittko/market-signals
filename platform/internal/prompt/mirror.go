package prompt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
)

type Clash struct {
	Gate    string `json:"gate"`
	Version int    `json:"version"`
}

type MirrorReport struct {
	Source   int     `json:"source"`
	Inserted int     `json:"inserted"`
	Updated  int     `json:"updated"`
	Skipped  int     `json:"skipped"`
	Clashes  []Clash `json:"clashes"`
}

// Mirror checks whole gate histories before writing. The engine owns imported
// activation flags. A collision with a local draft leaves that gate untouched.
func Mirror(ctx context.Context, d *sql.DB, path string) (MirrorReport, error) {
	src, cleanup, err := legacy.OpenCopy(path)
	if err != nil {
		return MirrorReport{}, err
	}
	defer cleanup()
	// Clear imported flags before switching to another version in either direction.
	rows, err := src.QueryContext(ctx, `SELECT id,gate,version,prompt,created_by,created_at,active
		FROM gate_prompts ORDER BY gate,active,version`)
	if err != nil {
		return MirrorReport{}, err
	}
	defer rows.Close()
	var drafts []Draft
	active := map[string]bool{}
	seen := map[Clash]bool{}
	for rows.Next() {
		var v Draft
		if err := rows.Scan(&v.ID, &v.Gate, &v.Version, &v.Prompt, &v.CreatedBy, &v.CreatedAt, &v.Active); err != nil {
			return MirrorReport{}, err
		}
		if trim(v.Prompt) != v.Prompt {
			return MirrorReport{}, fmt.Errorf("untrimmed engine prompt %d", v.ID)
		}
		if err := validate(v.Gate, v.Prompt, v.CreatedBy); err != nil {
			return MirrorReport{}, err
		}
		key := Clash{v.Gate, v.Version}
		if seen[key] {
			return MirrorReport{}, fmt.Errorf("duplicate engine prompt %s v%d", v.Gate, v.Version)
		}
		seen[key] = true
		if v.ID <= 0 || v.Version <= 0 || (v.Active != 0 && v.Active != 1) || active[v.Gate] {
			return MirrorReport{}, fmt.Errorf("invalid engine prompt %d or multiple active prompts for %s", v.ID, v.Gate)
		}
		active[v.Gate] = v.Active == 1
		t, err := legacy.ParseTime(v.CreatedAt)
		if err != nil {
			return MirrorReport{}, err
		}
		v.CreatedAt = db.TS(t)
		drafts = append(drafts, v)
	}
	if err := rows.Err(); err != nil {
		return MirrorReport{}, err
	}
	report := MirrorReport{Source: len(drafts), Clashes: []Clash{}}
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		clashed := map[string]bool{}
		for _, v := range drafts {
			var clash bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM prompt_versions
				WHERE (gate=$1 AND version=$2 AND (local OR prompt<>$3 OR engine_id<>$4 OR created_by<>$5 OR created_at<>$6))
				   OR (engine_id=$4 AND (gate<>$1 OR version<>$2)))`,
				v.Gate, v.Version, v.Prompt, v.ID, v.CreatedBy, v.CreatedAt).Scan(&clash)
			if err != nil {
				return err
			}
			if clash {
				clashed[v.Gate] = true
			}
		}
		for _, v := range drafts {
			if clashed[v.Gate] {
				report.Clashes = append(report.Clashes, Clash{v.Gate, v.Version})
				continue
			}
			if v.Active == 1 {
				if _, err := tx.ExecContext(ctx, `UPDATE prompt_versions SET active=0
					WHERE gate=? AND version<>? AND active=1`, v.Gate, v.Version); err != nil {
					return err
				}
			}
			var same bool
			err := tx.QueryRowContext(ctx, `SELECT engine_id IS ? AND active=? FROM prompt_versions
				WHERE gate=? AND version=?`, v.ID, v.Active, v.Gate, v.Version).Scan(&same)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				_, err = tx.ExecContext(ctx, `INSERT INTO prompt_versions(gate,version,prompt,created_by,created_at,active,engine_id)
					VALUES(?,?,?,?,?,?,?)`, v.Gate, v.Version, v.Prompt, v.CreatedBy, v.CreatedAt, v.Active, v.ID)
				report.Inserted++
			case err != nil:
				return err
			case same:
				report.Skipped++
			default:
				_, err = tx.ExecContext(ctx, `UPDATE prompt_versions SET engine_id=?,active=? WHERE gate=? AND version=?`,
					v.ID, v.Active, v.Gate, v.Version)
				report.Updated++
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return MirrorReport{}, err
	}
	return report, nil
}
