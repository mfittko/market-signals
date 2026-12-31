package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// ErrInvalid wraps every schema refusal, so a route can answer 400 instead of 500.
var ErrInvalid = errors.New("invalid settings")

// ErrNoSignals refuses a watched pair, a bot or an agent of a market whose bars the program does not store. The console
// and the copilot show its text.
var ErrNoSignals = errors.New("Signals for this instrument are not available yet, because the program does not store its bars. The chart and the price work without them.")

// noSignals is each symbol prefix that a price source other than oanda reserves.
var noSignals = regexp.MustCompile(`^(ALP|ALA|MAS)/`)

// NoSignals reports whether the program stores no bars of the symbol or pair, in any case and spacing.
func NoSignals(pair string) bool {
	return noSignals.MatchString(strings.ToUpper(strings.Join(strings.Fields(pair), "")))
}

// addsNoSignals reports whether after watches, names as the default, or gives a bot to a market without signals where
// before does not. An entry of an older store can stay, and its bot can be switched off.
func addsNoSignals(before, after map[string]any) bool {
	if slices.ContainsFunc(RemovedPairs(after, before), NoSignals) {
		return true
	}
	if inst, _ := after["instrument"].(string); NoSignals(inst) && inst != before["instrument"] {
		return true
	}
	was, _ := before["bot"].(map[string]any)
	now, _ := after["bot"].(map[string]any)
	old, _ := was["watchers"].(string)
	named, _ := now["watchers"].(string)
	for pair := range PairSet(named) {
		if NoSignals(pair) && !PairSet(old)[pair] {
			return true
		}
	}
	had, _ := was["bots"].(map[string]any)
	bots, _ := now["bots"].(map[string]any)
	for pair, entry := range bots {
		e, _ := entry.(map[string]any)
		stored, known := had[pair]
		if NoSignals(pair) && (!known || e["enabled"] == true && !sameJSON(stored, entry)) {
			return true
		}
	}
	// a flat bot that is switched on, or whose list becomes empty, can reach a pair that an older store already watches
	traded := flatPairs(before)
	return slices.ContainsFunc(flatPairs(after), func(p string) bool { return NoSignals(p) && !slices.Contains(traded, p) })
}

// flatPairs lists the pairs that an enabled flat bot names, or every watched pair when it names none.
func flatPairs(vals map[string]any) []string {
	bot, _ := vals["bot"].(map[string]any)
	csv, _ := bot["watchers"].(string)
	pairs := WatchedPairs(vals)
	maps.Copy(pairs, PairSet(csv))
	return flatBotPairs(vals, slices.Collect(maps.Keys(pairs)))
}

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

// FilterModelError refuses a choice for the alert filter that cannot work. Its text names the recovery.
type FilterModelError string

func (e FilterModelError) Error() string { return string(e) }

const (
	FilterNeedsKey     FilterModelError = `No API key is stored for the alert filter. Select openai or openai-compatible under "Chat and model" and save its key first.`
	FilterUsesKey      FilterModelError = `The alert filter uses this API key. Set the alert filter to "Same as Chat and model" first, then repeat the save.`
	FilterNeedsProgram FilterModelError = "The platform found no usable Claude Code program at its start. Choose another model for the alert filter, or install the program and restart the platform."
)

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

// Masked is the console view: every secret is replaced by Mask. goOnly keys and stored keys without a schema entry,
// such as the job owner flags of an older store, are left out.
func Masked(vals map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range vals {
		switch sp, ok := schema[k]; {
		case !ok || sp.goOnly:
		case sp.secret:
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
func Write(ctx context.Context, d *sql.DB, o Origin, patch map[string]any, base *int64) (out Snapshot, changed []string, err error) {
	err = db.Write(ctx, d, func(tx *sql.Tx) (err error) {
		out, changed, err = WriteTx(ctx, tx, o, patch, base)
		return err
	})
	if err != nil {
		return Snapshot{}, nil, err
	}
	return out, changed, nil
}

// WriteTx is Write in a transaction of the caller, who must roll it back after an error.
func WriteTx(ctx context.Context, tx *sql.Tx, o Origin, patch map[string]any, base *int64) (Snapshot, []string, error) {
	fail := func(err error) (Snapshot, []string, error) { return Snapshot{}, nil, err }
	if err := CheckAll(o, patch); err != nil {
		return fail(fmt.Errorf("%w: %s", ErrInvalid, err.Error()))
	}
	cur, err := Load(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if base != nil && *base != cur.Revision {
		return fail(StaleError{cur.Revision})
	}
	next := maps.Clone(cur.Values)
	changed := []string{} // an empty list, never JSON null
	for k, v := range patch {
		old, had := cur.Values[k]
		switch {
		case IsSecret(k) && v == Mask:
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
	out := Snapshot{Revision: cur.Revision, Values: next}
	if len(changed) == 0 {
		return out, changed, nil
	}
	sort.Strings(changed)
	// instrument and granularity count because they define the watched pair when no watchers entry has an instrument.
	if slices.ContainsFunc(changed, func(k string) bool {
		return k == "watchers" || k == "bot" || k == "instrument" || k == "granularity"
	}) {
		if addsNoSignals(cur.Values, next) {
			return fail(ErrNoSignals)
		}
		// The position rule comes before the bot rule: disabling the bot, the recovery of the bot rule, does not free the pair
		// while the position is open.
		removed := RemovedPairs(cur.Values, next)
		held, err := HeldPairs(ctx, tx, removed)
		if err != nil {
			return fail(err)
		}
		if len(held) > 0 {
			return fail(PositionError{held})
		}
		if pairs := flatBotPairs(next, removed); len(pairs) > 0 {
			return fail(PairError{pairs})
		}
		if err := out.CheckBotPairs(); err != nil {
			return fail(err)
		}
	}
	if own, _ := next[FilterModel].(map[string]any); own["provider"] == "openai" && Cleared("OPENAI_API_KEY", next["OPENAI_API_KEY"]) {
		if slices.Contains(changed, FilterModel) {
			return fail(FilterNeedsKey)
		}
		if slices.Contains(changed, "OPENAI_API_KEY") {
			return fail(FilterUsesKey)
		}
	}
	keys, err := json.Marshal(changed)
	if err != nil {
		return fail(err)
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO settings_revisions (source, keys) VALUES ($1, $2) RETURNING revision`,
		string(o), string(keys)).Scan(&out.Revision); err != nil {
		return fail(err)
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
			return fail(err)
		}
	}
	return out, changed, nil
}

// sameJSON compares two decoded JSON values. Marshal sorts object keys, so equal values give equal bytes.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
