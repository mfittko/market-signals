package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// ErrInvalid wraps every schema refusal, so a route can answer 400 instead of 500.
var ErrInvalid = errors.New("invalid settings")

// PairError refuses a write that leaves an enabled bot without its watcher pair.
type PairError struct{ Pairs []string }

func (e PairError) Error() string {
	return "an enabled bot needs its pair in the watcher list: " + strings.Join(e.Pairs, ", ")
}

// PositionError refuses a write that stops watching a pair an open Go paper position needs.
type PositionError struct{ Pairs []string }

func (e PositionError) Error() string {
	return "an open paper position needs its pair in the watcher list until it closes: " + strings.Join(e.Pairs, ", ")
}

// HeldPairs lists the pairs of removed that an open Go paper position needs. The Go bot settles a position only
// for a watched pair. A position without a timeframe needs every watched pair of its instrument.
func HeldPairs(ctx context.Context, q querier, removed []string) ([]string, error) {
	if len(removed) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT instrument, COALESCE(granularity, '') FROM ledger_positions WHERE closed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := map[string]bool{}
	for rows.Next() {
		var inst, gran string
		if err := rows.Scan(&inst, &gran); err != nil {
			return nil, err
		}
		open[NormPair(inst+"|"+gran)] = true
	}
	var held []string
	for _, p := range removed {
		inst, _, _ := strings.Cut(p, "|")
		if open[p] || open[inst+"|"] {
			held = append(held, p)
		}
	}
	return held, rows.Err()
}

// StaleError refuses a write whose base revision is not the current revision.
type StaleError struct{ Current int64 }

func (e StaleError) Error() string {
	return fmt.Sprintf("the settings changed since they were loaded; the current revision is %d", e.Current)
}

// Snapshot is the stored settings at one revision. Revision 0 means nothing is stored yet.
type Snapshot struct {
	Revision int64
	Values   map[string]any
}

// CheckBotPairs checks that every enabled combo has a watcher.
func (s Snapshot) CheckBotPairs() error {
	if missing := botsWithoutPair(s.Values); len(missing) > 0 {
		return PairError{missing}
	}
	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Load reads every stored key and the current revision in one statement, which is one snapshot on SQLite,
// so a write that commits during the read cannot pair the old revision with the new values.
func Load(ctx context.Context, q querier) (Snapshot, error) {
	snap := Snapshot{Values: map[string]any{}}
	// The row with a NULL key carries the revision; every other row is one stored key.
	rows, err := q.QueryContext(ctx, `SELECT NULL, NULL, COALESCE(max(revision), 0) FROM settings_revisions
		UNION ALL SELECT key, value, NULL FROM settings`)
	if err != nil {
		return snap, err
	}
	defer rows.Close()
	for rows.Next() {
		var k sql.NullString
		var raw []byte
		var rev sql.NullInt64
		if err := rows.Scan(&k, &raw, &rev); err != nil {
			return snap, err
		}
		if !k.Valid {
			snap.Revision = rev.Int64
			continue
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return snap, fmt.Errorf("settings key %s: %w", k.String, err)
		}
		snap.Values[k.String] = v
	}
	return snap, rows.Err()
}

// Masked is the console view: every secret is replaced by Mask and goOnly keys are left out.
func Masked(vals map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range vals {
		switch {
		case schema[k].goOnly:
		case IsSecret(k):
			out[k] = Mask
		default:
			out[k] = v
		}
	}
	return out
}

// Write validates patch for the origin and stores it as one revision. Each value replaces
// its key; a cleared value deletes it and a secret sent as Mask keeps the stored one. Keys
// whose value does not change are skipped, and a patch that changes nothing adds no revision.
// A non-nil base must equal the current revision, else the write stores nothing and returns
// StaleError. It returns the state after the write and the changed keys. db.Write makes the
// writes serial, so the revision check and the bot and position pair rules see one state.
func Write(ctx context.Context, d *sql.DB, o Origin, patch map[string]any, base *int64) (Snapshot, []string, error) {
	if err := CheckAll(o, patch); err != nil {
		return Snapshot{}, nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	var out Snapshot
	var changed []string
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		cur, err := Load(ctx, tx)
		if err != nil {
			return err
		}
		if base != nil && *base != cur.Revision {
			return StaleError{cur.Revision}
		}
		next := maps.Clone(cur.Values)
		changed = []string{} // an empty list, never JSON null
		for k, v := range patch {
			old, had := cur.Values[k]
			switch {
			case IsSecret(k) && v == Mask:
			// While Go owns the bot, the stored bot block is its combo switch; the flag is read in this transaction.
			case o == FromImport && k == "bot" && cur.Values[JobOwnerKey("bot")] == "go":
			case Cleared(k, v):
				if had {
					delete(next, k)
					changed = append(changed, k)
				}
			case !had || !sameJSON(old, v):
				next[k] = v
				changed = append(changed, k)
			}
		}
		out = Snapshot{Revision: cur.Revision, Values: next}
		if len(changed) == 0 {
			return nil
		}
		sort.Strings(changed)
		// The import mirrors the live file as it is; the rule binds the writers that the Go store owns.
		// instrument and granularity count because they define the watched pair when no watchers entry has an instrument.
		if o != FromImport && slices.ContainsFunc(changed, func(k string) bool {
			return k == "watchers" || k == "bot" || k == "instrument" || k == "granularity"
		}) {
			// The position rule comes first: disabling the bot, the recovery of the bot rule, does not free the pair
			// while the position is open.
			removed := RemovedPairs(cur.Values, next)
			held, err := HeldPairs(ctx, tx, removed)
			if err != nil {
				return err
			}
			if len(held) > 0 {
				return PositionError{held}
			}
			if pairs := flatBotPairs(next, removed); len(pairs) > 0 {
				return PairError{pairs}
			}
			if err := out.CheckBotPairs(); err != nil {
				return err
			}
		}
		keys, err := json.Marshal(changed)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO settings_revisions (source, keys) VALUES ($1, $2) RETURNING revision`,
			string(o), string(keys)).Scan(&out.Revision); err != nil {
			return err
		}
		for _, k := range changed {
			if v, ok := next[k]; ok {
				// JSON is bound as a string, because the value column's CHECK refuses a BLOB.
				var raw []byte
				if raw, err = json.Marshal(v); err == nil {
					_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value, revision) VALUES ($1, $2, $3)
						ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, revision = EXCLUDED.revision`, k, string(raw), out.Revision)
				}
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key = $1`, k)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, nil, err
	}
	return out, changed, nil
}

// sameJSON compares two decoded JSON values. Marshal sorts object keys, so equal values give equal bytes.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// ImportReport lists what one import run did. Skipped lists each key the schema refused as
// "key: reason". The reason can quote nested key names from the file, never a value.
type ImportReport struct {
	Revision int64    `json:"revision"`
	Changed  []string `json:"changed"`
	Skipped  []string `json:"skipped"`
	Notes    []string `json:"notes"`
}

// Import mirrors a legacy settings.json into the store, one way. A schema key absent from
// the file is deleted; a refused key keeps its stored value and is reported, except that a
// refused OPENAI_BASE_URL or OPENAI_API_KEY removes OPENAI_API_KEY (see importPatch). Job owners, BotModelCalls and the
// Go gate are never touched, nor is bot while jobOwner.bot is "go". Rerunning it on an unchanged file adds no revision.
func Import(ctx context.Context, d *sql.DB, path string) (ImportReport, error) {
	rep := ImportReport{Changed: []string{}, Skipped: []string{}, Notes: []string{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return rep, err
	}
	var file map[string]any
	if err := json.Unmarshal(b, &file); err != nil || file == nil {
		return rep, fmt.Errorf("%s is not a JSON object", path)
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s holds secrets and is readable by other users (mode %o); chmod 600 it", path, fi.Mode().Perm()))
	}
	patch, skipped := importPatch(file)
	rep.Skipped = append(rep.Skipped, skipped...)
	snap, changed, err := Write(ctx, d, FromImport, patch, nil)
	rep.Revision, rep.Changed = snap.Revision, changed
	return rep, err
}

// importPatch builds the import's write patch and the sorted list of refused keys. It trims OPENAI_BASE_URL and
// consoleUrl, as the engine does, so a blank value clears the stored one. A refused OPENAI_BASE_URL keeps its stored value and removes OPENAI_API_KEY
// from the store (fail closed), and so does a refused OPENAI_API_KEY, so the gateway reports not_configured.
func importPatch(file map[string]any) (map[string]any, []string) {
	patch, skipped := map[string]any{}, []string{}
	for k, sp := range schema {
		if !sp.goOnly && k != NoTradeGate {
			patch[k] = nil
		}
	}
	baseRefused, keyRefused := false, false
	for k, v := range file {
		if k == NoTradeGate {
			continue
		}
		if s, ok := v.(string); ok && (k == "OPENAI_BASE_URL" || k == "consoleUrl") {
			v = strings.TrimSpace(s) // the engine trims both before use: a padded URL imports and a blank one clears
		}
		if err := Check(FromImport, k, v); err != nil {
			skipped = append(skipped, err.Error())
			delete(patch, k)
			baseRefused = baseRefused || k == "OPENAI_BASE_URL"
			keyRefused = keyRefused || k == "OPENAI_API_KEY"
			continue
		}
		patch[k] = v
	}
	// A refused base URL keeps its stored value, so any key, new or stored, would go to that stale endpoint or to
	// official OpenAI. A refused key would keep the stored key while the base URL imports or clears, so it would go
	// to an endpoint it was never paired with. Fail closed in both cases: remove the key, and the gateway reports
	// not_configured.
	switch {
	case baseRefused:
		if v, ok := patch["OPENAI_API_KEY"]; !ok || !Cleared("OPENAI_API_KEY", v) {
			skipped = append(skipped, "OPENAI_API_KEY: removed because OPENAI_BASE_URL was refused")
		}
		patch["OPENAI_API_KEY"] = nil
	case keyRefused:
		skipped = append(skipped, "OPENAI_API_KEY: removed because its value was refused")
		patch["OPENAI_API_KEY"] = nil
	}
	sort.Strings(skipped)
	return patch, skipped
}
