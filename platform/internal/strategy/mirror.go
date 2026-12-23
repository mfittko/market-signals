package strategy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
)

// Clash is an engine version of a clashed name. A name clashes when one of its engine versions is
// stored as a local chat draft or with a different prompt, when its engine id is stored on another
// version, or when it differs only in case from a console name. A different prompt is no clash for a version that
// the engine created, deleted and saved again under a new id; Recreated lists such a version in the same shape.
type Clash struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

type MirrorReport struct {
	Source    int     `json:"source"`
	Inserted  int     `json:"inserted"`
	Skipped   int     `json:"skipped"` // already stored with the same prompt
	Clashes   []Clash `json:"clashes"`
	Recreated []Clash `json:"recreated"` // was released or stored under another engine id; the engine's row replaced it
}

// Mirror copies the engine strategy versions that the store does not hold yet, with the engine's
// flags and row id, so a rerun on unchanged input inserts nothing. Each run copies `active` and `archived`
// for every engine version, also when the console created the stored row, and fills a missing engine id. An
// active engine version clears `active` on every other version of the name, so the engine wins over the
// console until it stops writing. Mirror releases a version the engine deleted: it negates the engine id and
// clears `active`, and the row keeps its text. When the engine saves that version again under a new id, the
// engine's row replaces the stored one. Mirror finds every clashed name before the first write
// and leaves such a name untouched, so one name never mixes console and engine histories. Specs are
// mirrored as the engine stores them.
func Mirror(ctx context.Context, d *sql.DB, sqlitePath string) (MirrorReport, error) {
	rows, err := legacy.ReadStrategies(ctx, sqlitePath)
	if err != nil {
		return MirrorReport{}, err
	}
	// a source without versions counts as a wrong file, because mirroring it would release every engine version
	if len(rows) == 0 {
		return MirrorReport{}, fmt.Errorf("engine database %s holds no strategies", sqlitePath)
	}
	rep := MirrorReport{Source: len(rows), Clashes: []Clash{}, Recreated: []Clash{}}
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		clashed := map[string]bool{}
		// the caller holds the stack lock, so no api writes strategies while the mirror runs
		for _, s := range rows {
			var clash bool
			// lower() folds ASCII only on SQLite, so a case clash with non-ASCII letters goes unseen there
			if err := tx.QueryRowContext(ctx, `SELECT
				EXISTS (SELECT 1 FROM strategies WHERE name<>$1 AND lower(name)=lower($1) AND created_by='console')
				OR EXISTS (SELECT 1 FROM strategies WHERE name=$1 AND version=$2 AND (
					(created_by='chat' AND engine_id IS NULL)
					OR (prompt<>$3 AND (engine_id IS NULL OR engine_id=$4 OR created_by='console'))))
				OR EXISTS (SELECT 1 FROM strategies WHERE engine_id=$4 AND (name<>$1 OR version<>$2))`,
				s.Name, s.Version, s.Prompt, s.ID).Scan(&clash); err != nil {
				return err
			}
			if clash {
				clashed[s.Name] = true
			}
		}
		// an empty list must encode as [], because json_each reads null as one NULL row
		live, clashes := make([]int64, 0, len(rows)), []string{}
		for _, s := range rows {
			live = append(live, s.ID)
		}
		for name := range clashed {
			clashes = append(clashes, name)
		}
		liveJSON, err := json.Marshal(live)
		if err != nil {
			return err
		}
		clashesJSON, err := json.Marshal(clashes)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE strategies SET engine_id=-abs(engine_id), active=false
			WHERE engine_id IS NOT NULL AND engine_id NOT IN (SELECT value FROM json_each($1))
			AND name NOT IN (SELECT value FROM json_each($2))`, string(liveJSON), string(clashesJSON)); err != nil {
			return err
		}
		for _, s := range rows {
			if clashed[s.Name] {
				rep.Clashes = append(rep.Clashes, Clash{s.Name, s.Version})
				continue
			}
			// the engine deleted this version and saved it again under a new id; no journal row used the old one
			replaced, err := affected(tx.ExecContext(ctx, `DELETE FROM strategies WHERE name=$1 AND version=$2 AND engine_id<>$3`, s.Name, s.Version, s.ID))
			if err != nil {
				return err
			}
			inserted, err := affected(tx.ExecContext(ctx, legacy.StrategyInsert, s.Args()...))
			if err != nil {
				return err
			}
			switch {
			case replaced == 1:
				rep.Recreated = append(rep.Recreated, Clash{s.Name, s.Version})
			case inserted == 1:
				rep.Inserted++
			default:
				rep.Skipped++
			}
			// a version stored without an engine id gets its id here
			if _, err := tx.ExecContext(ctx, `UPDATE strategies SET engine_id=$3, active=$4, archived=$5
				WHERE name=$1 AND version=$2`, s.Name, s.Version, s.ID, s.Active, s.Archived); err != nil {
				return err
			}
			// one active version per name, as the engine and the console keep it
			if s.Active {
				if _, err := tx.ExecContext(ctx, `UPDATE strategies SET active=false WHERE name=$1 AND version<>$2 AND active`, s.Name, s.Version); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return MirrorReport{}, err
	}
	return rep, nil
}

func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
