package strategy

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
)

// BotFor is the per-combo bot config, the shape resolveBotFor in scripts/bot.mjs returns.
// A combo without a bot has Configured false and every other field empty.
type BotFor struct {
	Configured            bool     `json:"configured"`
	Enabled               bool     `json:"enabled"`
	StrategyID            *int64   `json:"strategyId"`
	StrategyName          *string  `json:"strategyName"`
	RiskPct               *float64 `json:"riskPct"`
	AllocationPct         *float64 `json:"allocationPct"`
	KillSwitchDrawdownPct *float64 `json:"killSwitchDrawdownPct"`
}

// Active is the active version of one strategy name.
type Active struct {
	Name        string
	Version     int
	Prompt      string
	Instruments string // the combo scope CSV; empty holds every combo
}

// InScope ports the scope check of runBot in scripts/bot.mjs: an empty Instruments holds every combo, else the
// normalized CSV must list instrument|granularity.
func (a Active) InScope(instrument, granularity string) bool {
	if a.Instruments == "" {
		return true
	}
	for _, c := range strings.Split(a.Instruments, ",") {
		if normCombo(c) == instrument+"|"+granularity {
			return true
		}
	}
	return false
}

// Lookup reads the strategy store. Each found flag is false when no row matches.
type Lookup interface {
	// ActiveName returns the name of some active strategy (the legacy single-bot config).
	ActiveName(ctx context.Context) (string, bool, error)
	// NameByEngineID returns the name of the row with an engine id, archived rows included.
	NameByEngineID(ctx context.Context, id int64) (string, bool, error)
	ActiveByName(ctx context.Context, name string) (Active, bool, error)
}

// normCombo is the engine's one combo-key normalization rule.
func normCombo(k string) string {
	parts := strings.Split(k, "|")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return strings.Join(parts, "|")
}

// object reads v as the engine reads `typeof v === 'object'`: an array is an object without fields.
func object(v any) (map[string]any, bool) {
	switch x := v.(type) {
	case map[string]any:
		return x, true
	case []any:
		return map[string]any{}, true
	}
	return nil, false
}

func positive(v any) *float64 {
	if n, ok := v.(float64); ok && n > 0 {
		return &n
	}
	return nil
}

// BotEntry finds the entry of combo, "<instrument>|<granularity>", in the bots map of the settings, with its stored key.
// The entry is nil when the combo has none.
func BotEntry(bots map[string]any, combo string) (string, map[string]any) {
	if entry, ok := object(bots[combo]); ok || bots[combo] != nil {
		return combo, entry
	}
	// shortcut: Go maps have no key order, so among keys that normalize alike the
	// first sorted key wins where the engine takes the first written; the write path normalizes keys.
	for _, k := range slices.Sorted(maps.Keys(bots)) {
		if normCombo(k) == combo {
			if entry, ok := object(bots[k]); ok {
				return k, entry
			}
		}
	}
	return "", nil
}

// ResolveBotFor ports resolveBotFor in scripts/bot.mjs. settings is the decoded settings.json.
func ResolveBotFor(ctx context.Context, settings map[string]any, instrument, granularity string, lk Lookup) (BotFor, error) {
	bot, _ := settings["bot"].(map[string]any)
	key := instrument + "|" + granularity
	var entry map[string]any
	if bots, ok := object(bot["bots"]); ok {
		// once a bots map exists, the legacy flat branch is dead
		_, entry = BotEntry(bots, key)
	} else if bot["enabled"] == true {
		// legacy flat config: the watchers CSV (or every combo when unset) binds the globally active strategy
		csv, _ := bot["watchers"].(string)
		csv = strings.TrimSpace(csv)
		match := csv == ""
		for _, c := range strings.Split(csv, ",") {
			if c = normCombo(c); csv != "" && c != "" && c != "|" && c == key {
				match = true
			}
		}
		if match {
			name, ok, err := lk.ActiveName(ctx)
			if err != nil {
				return BotFor{}, err
			}
			entry = map[string]any{"enabled": true, "strategyName": nil}
			if ok {
				entry["strategyName"] = name
			}
		}
	}
	if entry == nil {
		return BotFor{}, nil
	}

	var legacyID *int64
	// the engine keeps an id beyond 2^53 and its lookup misses; Go drops it so int64 never overflows
	if n, ok := entry["strategyId"].(float64); ok && isInt(n) && math.Abs(n) <= 1<<53 {
		id := int64(n)
		legacyID = &id
	}
	b := BotFor{
		Configured:            true,
		Enabled:               entry["enabled"] == true,
		StrategyID:            legacyID,
		RiskPct:               positive(entry["riskPct"]),
		AllocationPct:         positive(entry["allocationPct"]),
		KillSwitchDrawdownPct: positive(entry["killSwitchDrawdownPct"]),
	}
	raw, named := entry["strategyName"]
	if s, ok := raw.(string); ok && s != "" {
		b.StrategyName = &s
	} else if !named && legacyID != nil {
		// a legacy row id resolves to its name, archived rows included, then follows that name's active version
		name, ok, err := lk.NameByEngineID(ctx, *legacyID)
		if err != nil {
			return BotFor{}, err
		}
		if ok {
			b.StrategyName = &name
		}
	}
	if named && raw == nil {
		// an explicit null name is a deliberate detach: drop the legacy id too
		b.StrategyID = nil
	}
	return b, nil
}

// ResolvedStrategy ports resolvedStrategy in scripts/bot.mjs: the active version of the bot's strategy name.
func ResolvedStrategy(ctx context.Context, lk Lookup, b BotFor) (Active, bool, error) {
	if b.StrategyName == nil || *b.StrategyName == "" {
		return Active{}, false, nil
	}
	return lk.ActiveByName(ctx, *b.StrategyName)
}

// Querier is the read side of a database or transaction.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store is the database Lookup.
type Store struct{ Q Querier }

func found[T any](v T, err error) (T, bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

const firstRow = ` ORDER BY CASE WHEN engine_id>0 THEN engine_id END NULLS LAST, name, version LIMIT 1`

// ActiveName picks the first active row in engine id order, as the engine's unordered SQLite read does. Rows the
// engine does not hold, with a missing or negative engine id, follow in name and version order.
func (s Store) ActiveName(ctx context.Context) (string, bool, error) {
	var n string
	err := s.Q.QueryRowContext(ctx, `SELECT name FROM strategies WHERE active`+firstRow).Scan(&n)
	return found(n, err)
}

// Activated is the Store whose ActiveName answers as it will after the activation of Version of the strategy Name.
type Activated struct {
	Store
	Name    string
	Version int
}

func (a Activated) ActiveName(ctx context.Context) (string, bool, error) {
	var n string
	err := a.Q.QueryRowContext(ctx, `SELECT name FROM strategies WHERE CASE WHEN name=$1 THEN version=$2 ELSE active END`+firstRow,
		a.Name, a.Version).Scan(&n)
	return found(n, err)
}

func (s Store) NameByEngineID(ctx context.Context, id int64) (string, bool, error) {
	var n string
	// a negative engine_id marks a version the engine deleted
	err := s.Q.QueryRowContext(ctx, `SELECT name FROM strategies WHERE engine_id=$1 AND engine_id>0`, id).Scan(&n)
	return found(n, err)
}

// ActiveByName returns the one active version of a name: the engine and the console each keep
// one active version per name. It differs from the engine's read in two cases. In a tie, a state no writer
// produces, ORDER BY takes the highest version, and the engine's unordered read takes the first row in id
// order. An archived version can keep its active flag, and no bot may trade it, so it is not found here; the
// engine's read has no archived filter and still returns it.
func (s Store) ActiveByName(ctx context.Context, name string) (Active, bool, error) {
	var a Active
	err := s.Q.QueryRowContext(ctx, `SELECT name, version, prompt, coalesce(instruments,'') FROM strategies
		WHERE name=$1 AND active AND NOT archived ORDER BY version DESC LIMIT 1`, name).Scan(&a.Name, &a.Version, &a.Prompt, &a.Instruments)
	return found(a, err)
}
