package settings

import (
	"cmp"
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
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// ErrInvalid wraps every schema refusal, so a route can answer 400 instead of 500.
var ErrInvalid = errors.New("invalid settings")

// ErrNoSignals refuses an agent, a prediction or an alert rule of an instrument of NoSignals, and such an instrument as the
// default. The console and the copilot show its text.
var ErrNoSignals = errors.New("This is not available yet for Alpaca instruments. Signal alerts, the chart and the price work.")

// noSignals is each symbol prefix that a price source other than oanda reserves.
var noSignals = regexp.MustCompile(`^(ALP|ALA|MAS)/`)

// NoSignals reports whether the symbol or pair, in any case and spacing, belongs to another source than oanda. Such an
// instrument has no agent, prediction or alert rule. Only an AlpacaPair of it can be watched, and only an AlpacaBotPair can
// have a bot.
func NoSignals(pair string) bool {
	return noSignals.MatchString(strings.ToUpper(strings.Join(strings.Fields(pair), "")))
}

var alpacaPair = regexp.MustCompile(`^ALP/[^|]+\|(M1|M5|M15|M30)$`)

// AlpacaPair reports whether the pair, in the form of NormPair, is one of Alpaca that can have signals.
func AlpacaPair(pair string) bool { return alpacaPair.MatchString(pair) }

// AlpacaBotPair reports whether the pair, in the form of NormPair, is one of Alpaca that can have a paper bot. In M1, a
// correction of the bar often arrives before the decision is booked.
func AlpacaBotPair(pair string) bool { return AlpacaPair(pair) && !strings.HasSuffix(pair, "|M1") }

// alpacaPairs is the highest number of watched pairs of Alpaca. The keeper sends one request per pair and due bar, and the
// charts and prices of the console need the rest of the 200 requests per minute.
const alpacaPairs = 20

// AlpacaPairError refuses a new watched pair or a bot of Alpaca. Its text names the recovery.
type AlpacaPairError string

func (e AlpacaPairError) Error() string { return string(e) }

const (
	AlpacaTimeframe AlpacaPairError = "Alpaca instruments have no signal alerts in this timeframe. Choose M1, M5, M15 or M30."
	AlpacaPairLimit AlpacaPairError = "20 pairs of Alpaca instruments are watched already, which is the limit. Stop watching another Alpaca pair first."
	AlpacaMissing   AlpacaPairError = "This Alpaca instrument does not exist or was removed. Add it again in Settings, tab Providers."
	AlpacaFlatBot   AlpacaPairError = "A paper bot without a list of pairs is on and would trade this instrument. Name the pairs of the bot in bot.watchers or switch it off first."
	AlpacaNoBot     AlpacaPairError = "This pair cannot have a paper bot. For an Alpaca instrument, choose M5, M15 or M30, or choose another instrument."
)

// checkAlpacaPairs refuses a pair of another source than oanda that after watches and before does not, unless it is an
// AlpacaPair within the limit whose instrument is stored. A store with more pairs, or with a pair of a missing instrument,
// can still remove one.
func checkAlpacaPairs(ctx context.Context, tx *sql.Tx, before, after map[string]any) error {
	added := slices.DeleteFunc(RemovedPairs(after, before), func(p string) bool { return !NoSignals(p) })
	for _, pair := range added {
		if !strings.HasPrefix(pair, "ALP/") {
			return ErrNoSignals
		}
		if !AlpacaPair(pair) {
			return AlpacaTimeframe
		}
	}
	watched := WatchedPairs(after)
	maps.DeleteFunc(watched, func(p string, _ bool) bool { return !NoSignals(p) })
	if len(added) > 0 && len(watched) > alpacaPairs {
		return AlpacaPairLimit
	}
	for _, pair := range added {
		symbol, _, _ := strings.Cut(pair, "|")
		var stored bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM instruments WHERE symbol = $1)`, symbol).Scan(&stored); err != nil {
			return err
		}
		if !stored {
			return AlpacaMissing
		}
	}
	return nil
}

// checkAlpacaBots refuses an instrument of NoSignals that after names as the default and before does not, and a new bot on a
// pair of NoSignals that is no AlpacaBotPair. An entry of an older store can stay, and its bot can be switched off. A flat
// bot without a list gets no pair of NoSignals, because the watch of a pair must not start a bot.
func checkAlpacaBots(before, after map[string]any) error {
	if inst, _ := after["instrument"].(string); NoSignals(inst) && inst != before["instrument"] {
		return ErrNoSignals
	}
	refused := func(pair string) bool { return NoSignals(pair) && !AlpacaBotPair(NormPair(pair)) }
	was, _ := before["bot"].(map[string]any)
	now, _ := after["bot"].(map[string]any)
	old, _ := was["watchers"].(string)
	named, _ := now["watchers"].(string)
	for pair := range PairSet(named) {
		if refused(pair) && !PairSet(old)[pair] {
			return AlpacaNoBot
		}
	}
	had, _ := was["bots"].(map[string]any)
	bots, _ := now["bots"].(map[string]any)
	for pair, entry := range bots {
		e, _ := entry.(map[string]any)
		stored, known := had[pair]
		if refused(pair) && (!known || e["enabled"] == true && !sameJSON(stored, entry)) {
			return AlpacaNoBot
		}
	}
	// a flat bot that is switched on, or whose list becomes empty, can reach a pair that an older store already watches
	traded := flatPairs(before)
	for _, pair := range flatPairs(after) {
		switch {
		case !NoSignals(pair) || slices.Contains(traded, pair):
		case strings.TrimSpace(named) == "":
			return AlpacaFlatBot
		case refused(pair):
			return AlpacaNoBot
		}
	}
	return nil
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

// Use is one thing that needs the prices of an instrument, and the step that ends it.
type Use struct {
	Symbol   string `json:"symbol"`
	Use      string `json:"use"`
	Recovery string `json:"recovery"`
}

const (
	waitClosed = "Wait until its stop or target closes it."
	botUnwatch = "Switch the bot off, then stop watching the pair."
)

// useKinds names each kind of use, in the order of the answer.
var useKinds = [...]struct{ name, recovery string }{
	{"Open paper position", waitClosed},
	{"Open agent position", waitClosed},
	{"Paper bot", botUnwatch},
	{"Watched pair", "Stop watching the pair."},
	{"Default pair", "Watch another pair first."},
	{"Alert rule", "Delete the rule or wait until it expires."},
	{"Agent", "Switch the agent off."},
}

// Uses lists the uses of each instrument. vals are the settings, and q gives the positions, the alert rules and the agents.
// A bot or an agent that is off and an expired rule are no use. The console shows no mock agent, so nobody could switch
// it off, and it is no use either.
func Uses(ctx context.Context, q querier, vals map[string]any) (map[string][]Use, error) {
	type found struct {
		symbol string
		kind   int // the index in useKinds
		detail string
	}
	var all []found
	add := func(kind int, pairs ...string) {
		for _, p := range pairs {
			symbol, gran, _ := strings.Cut(p, "|")
			all = append(all, found{symbol, kind, gran})
		}
	}
	bot, _ := vals["bot"].(map[string]any)
	bots, _ := bot["bots"].(map[string]any)
	for pair, entry := range bots {
		if e, _ := entry.(map[string]any); e["enabled"] == true {
			add(2, NormPair(pair))
		}
	}
	add(2, flatPairs(vals)...)
	watched := 3
	if len(listedPairs(vals)) == 0 {
		watched = 4
	}
	add(watched, slices.Collect(maps.Keys(WatchedPairs(vals)))...)
	rows, err := q.QueryContext(ctx, `SELECT instrument, 0, COALESCE(granularity, '') FROM ledger_positions WHERE closed_at IS NULL
		UNION ALL SELECT instrument, 1, granularity FROM shadow_positions WHERE status = 'open'
		UNION ALL SELECT instrument, 5, timeframe FROM alert_rules WHERE expires_at > $1
		UNION ALL SELECT instrument, 6, COALESCE(NULLIF(name, ''), id) FROM agents WHERE enabled AND runtime <> 'mock'`, db.TS(time.Now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f found
		if err := rows.Scan(&f.symbol, &f.kind, &f.detail); err != nil {
			return nil, err
		}
		all = append(all, f)
	}
	slices.SortFunc(all, func(a, b found) int {
		return cmp.Or(cmp.Compare(a.symbol, b.symbol), cmp.Compare(a.kind, b.kind), cmp.Compare(a.detail, b.detail))
	})
	out := map[string][]Use{}
	for _, f := range slices.Compact(all) {
		kind := useKinds[f.kind]
		out[f.symbol] = append(out[f.symbol], Use{f.symbol, strings.TrimSpace(kind.name + " " + f.detail), kind.recovery})
	}
	return out, rows.Err()
}

// hiddenList is the stored list of OandaHidden. A value that the schema refuses counts as not stored.
func hiddenList(vals map[string]any) (list []string) {
	if v := vals[OandaHidden]; symbols(v) == nil {
		for _, s := range v.([]any) {
			list = append(list, s.(string))
		}
	}
	return list
}

// Hidden lists the instruments that the console leaves out: those of the stored list without a use. An instrument in use is
// always shown. Without a stored list it reads nothing.
func Hidden(ctx context.Context, q querier, vals map[string]any) ([]string, error) {
	list := hiddenList(vals)
	if len(list) == 0 {
		return nil, nil
	}
	uses, err := Uses(ctx, q, vals)
	return slices.DeleteFunc(list, func(s string) bool { return len(uses[s]) > 0 }), err
}

// Off reports whether the operator switched OANDA off. A stored value of another type counts as not stored.
func Off(vals map[string]any) bool { return vals[OandaOff] == true }

// Holding lists the uses that forbid to switch OANDA off, by symbol: the open positions and the bots that are on. The pair of
// a bot can stay watched, so its recovery is shorter here.
func Holding(uses map[string][]Use) (held []Use) {
	for _, symbol := range slices.Sorted(maps.Keys(uses)) {
		for _, u := range uses[symbol] {
			if u.Recovery == botUnwatch {
				u.Recovery = "Switch the bot off."
			} else if u.Recovery != waitClosed {
				continue
			}
			if !NoSignals(symbol) {
				held = append(held, u)
			}
		}
	}
	return held
}

// Removal returns the patch for WriteTx that takes the pairs of symbol out of the watched and the muted list and drops its
// bots, their leverage and its pairs of a flat bot, so that the instrument can be deleted. It refuses while one of these
// bots is on and while no other instrument is watched. With closed, the paper positions of symbol are closed already, and
// it also refuses while one is open.
func Removal(ctx context.Context, q querier, symbol string, closed bool) (map[string]any, error) {
	snap, err := Load(ctx, q)
	if err != nil {
		return nil, err
	}
	uses, err := Uses(ctx, q, snap.Values)
	if err != nil {
		return nil, err
	}
	of := func(pair string) bool {
		inst, _, _ := strings.Cut(NormPair(pair), "|")
		return inst == symbol
	}
	var held []Use
	for _, u := range uses[symbol] {
		switch {
		case u.Recovery == botUnwatch:
			u.Recovery = "Switch the bot off."
		case closed && strings.HasPrefix(u.Use, useKinds[0].name):
			u.Recovery = "Remove the instrument again."
		default:
			continue
		}
		held = append(held, u)
	}
	others := WatchedPairs(snap.Values)
	maps.DeleteFunc(others, func(pair string, _ bool) bool { return of(pair) })
	if len(others) == 0 {
		held = append(held, Use{symbol, "Only watched pair", "Watch another pair first."})
	}
	if len(held) > 0 {
		return nil, UseError{"This instrument cannot be removed now.", held}
	}
	patch := map[string]any{}
	for _, key := range []string{"watchers", "mutedPairs"} {
		if csv, ok := snap.Values[key].(string); ok {
			patch[key] = strings.Join(slices.DeleteFunc(strings.Split(csv, ","), of), ",")
		}
	}
	if inst, _ := snap.Values["instrument"].(string); of(inst) {
		patch["instrument"] = nil // the default pair, which no list needs now
	}
	bot, _ := snap.Values["bot"].(map[string]any)
	before, _ := json.Marshal(bot)
	for _, key := range []string{"bots", "leverage"} {
		entries, _ := bot[key].(map[string]any)
		maps.DeleteFunc(entries, func(key string, _ any) bool { return of(key) }) // an empty map of bots stays: without one, bot is a flat bot
	}
	if csv, _ := bot["watchers"].(string); strings.TrimSpace(csv) != "" {
		csv = strings.Join(slices.DeleteFunc(strings.Split(csv, ","), of), ",")
		bot["watchers"] = csv
		if strings.TrimSpace(csv) == "" && bot["bots"] == nil {
			bot["bots"] = map[string]any{} // a blank list would give a flat bot every pair
		}
	}
	// a block without a change stays out: a bad value of another instrument in an older store would refuse the write
	if after, _ := json.Marshal(bot); string(after) != string(before) {
		patch["bot"] = bot
	}
	return patch, nil
}

// Blocked names the setting that stops the prices of an instrument of OANDA, OandaOff or OandaHidden, or "" when it gets
// prices. An open position or a bot that is on always gets them. It reads the uses only when a setting names the instrument.
func Blocked(ctx context.Context, q querier, symbol string) (string, error) {
	choice, err := read(ctx, q, `SELECT key, value, NULL FROM settings WHERE key IN ('`+OandaHidden+`', '`+OandaOff+`')`)
	if err != nil {
		return "", err
	}
	off, hidden := Off(choice.Values), slices.Contains(hiddenList(choice.Values), symbol)
	if !off && !hidden {
		return "", nil
	}
	all, err := Load(ctx, q)
	if err != nil {
		return "", err
	}
	uses, err := Uses(ctx, q, all.Values)
	switch used := uses[symbol]; {
	case err != nil:
		return "", err
	case off && len(Holding(map[string][]Use{symbol: used})) == 0:
		return OandaOff, nil
	case hidden && len(used) == 0:
		return OandaHidden, nil
	}
	return "", nil
}

// checkOff refuses a write that switches OANDA off while something holds it on, and one that switches a bot on while it is
// off. A conflict that the store holds already stays possible, so a write can remove one of several.
func checkOff(ctx context.Context, q querier, before, after map[string]any) error {
	if !Off(after) {
		return nil
	}
	uses, err := Uses(ctx, q, after)
	if err != nil {
		return err
	}
	held, reason := Holding(uses), "OANDA cannot be switched off now."
	if Off(before) {
		if uses, err = Uses(ctx, q, before); err != nil {
			return err
		}
		known := Holding(uses)
		held = slices.DeleteFunc(held, func(u Use) bool { return slices.Contains(known, u) })
		for i := range held {
			held[i].Recovery = "Switch OANDA on first."
		}
		reason = "OANDA is switched off, so the bot would get no prices."
	}
	if len(held) > 0 {
		return UseError{Reason: reason, Uses: held}
	}
	return nil
}

// UseError refuses a write that takes the prices or the place in the console from something that needs them.
type UseError struct {
	Reason string
	Uses   []Use
}

func (e UseError) Error() string {
	text := e.Reason
	for _, u := range e.Uses {
		text += fmt.Sprintf(" %s, %s: %s", u.Symbol, u.Use, u.Recovery)
	}
	return text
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
	return read(ctx, q, `SELECT NULL, NULL, COALESCE(max(revision), 0) FROM settings_revisions
		UNION ALL SELECT key, value, NULL FROM settings`)
}

// read scans the rows of query: a row with a NULL key carries the revision, and every other row is one stored key.
func read(ctx context.Context, q querier, query string) (Snapshot, error) {
	snap := Snapshot{Values: map[string]any{}}
	rows, err := q.QueryContext(ctx, query)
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
		refused := checkAlpacaBots(cur.Values, next)
		if refused != nil && (slices.Contains(changed, "bot") || slices.Contains(changed, "instrument")) {
			return fail(refused)
		}
		if err := checkAlpacaPairs(ctx, tx, cur.Values, next); err != nil {
			return fail(err)
		}
		if refused != nil { // the bot did not change, so a flat bot without a list would trade the new pair
			return fail(refused)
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
	// Only a newly hidden instrument needs the check: one of the stored list that gets a use is shown again.
	if slices.Contains(changed, OandaHidden) {
		uses, err := Uses(ctx, tx, next)
		if err != nil {
			return fail(err)
		}
		var held []Use
		before := hiddenList(cur.Values)
		for _, s := range hiddenList(next) {
			if !slices.Contains(before, s) {
				held = append(held, uses[s]...)
			}
		}
		if len(held) > 0 {
			return fail(UseError{"An instrument in use cannot be hidden.", held})
		}
	}
	if err := checkOff(ctx, tx, cur.Values, next); err != nil {
		return fail(err)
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
