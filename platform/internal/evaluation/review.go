package evaluation

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// The verdicts of a review. None of them changes a strategy.
const (
	TooEarly = "too early"
	Retire   = "retire"
	Keep     = "keep"
	Watch    = "watch"
)

// checkpoints are the entry days at which a version gets a decision. A verdict at each review would find a difference
// by chance for about every fourth version without an edge, so more checkpoints need a new simulation.
var checkpoints = [...]int{60, 120, 240}

// Review is one verdict per strategy that the Go bot can trade, in name order.
type Review struct {
	Reset   *time.Time    `json:"reset"` // the newest balance reset, from which the trades count; null without one
	Entries []ReviewEntry `json:"entries"`
}

// ReviewEntry has the numbers of the review time. Decision has the numbers that gave the verdict.
type ReviewEntry struct {
	Name     string    `json:"name"`
	Version  int       `json:"version"`
	Pairs    []string  `json:"pairs"` // INSTRUMENT|GRANULARITY
	Verdict  string    `json:"verdict"`
	Reason   string    `json:"reason"`
	Trades   int       `json:"trades"`
	Days     int       `json:"days"`
	MeanR    *float64  `json:"meanR"`
	ExcessR  *float64  `json:"excessR"`  // null without a comparison with random entries
	Decision *Decision `json:"decision"` // null while the verdict is too early
}

// Decision holds the numbers of the newest decided checkpoint. The verdict follows from them alone.
type Decision struct {
	Checkpoint      int        `json:"checkpoint"`
	Days            int        `json:"days"`
	MeanR           float64    `json:"meanR"`
	ExcessR         float64    `json:"excessR"`
	ExcessRInterval [2]float64 `json:"excessRInterval"` // 99% interval
}

// ReviewStrategies gives each strategy of an enabled bot on a watched pair its verdict. vals is the decoded settings.
// earlier is the stored reviews, newest first. The newest one with the same strategy version holds its last decision.
func ReviewStrategies(ctx context.Context, tx *sql.Tx, vals map[string]any, earlier []Review) (Review, error) {
	active, pairs, err := TradedStrategies(ctx, tx, vals)
	if err != nil {
		return Review{}, err
	}
	reset, _, err := ledger.BalanceReset(ctx, tx)
	if err != nil {
		return Review{}, err
	}
	board, err := readTrades(ctx, tx)
	if err != nil {
		return Review{}, err
	}
	r := Review{Reset: reset, Entries: []ReviewEntry{}}
	for _, name := range slices.Sorted(maps.Keys(active)) {
		version := active[name].Version
		var row ScoreRow // stays empty for a version without trades
		for _, s := range board {
			if s.Name != nil && *s.Name == name && *s.DBVersion == version {
				row = s
			}
		}
		e := ReviewEntry{Name: name, Version: version, Pairs: pairs[name], Trades: row.Trades, Days: row.Days, MeanR: row.MeanR}
		if row.Baseline != nil {
			e.ExcessR = &row.Baseline.ExcessR
		}
		e.Decision = decide(row, lastDecision(earlier, reset, name, version))
		e.Verdict, e.Reason = e.Decision.verdict()
		if e.Decision == nil {
			e.Reason = fmt.Sprintf("The version has %d of the %d entry days that the first decision needs.", row.Days, checkpoints[0])
			if row.Days >= checkpoints[0] {
				e.Reason = "The version has enough entry days, but the comparison with random entries is missing."
			}
		}
		r.Entries = append(r.Entries, e)
	}
	return r, nil
}

// TradedStrategies returns the active version and the pairs of each strategy that the bot can trade, by strategy name.
// A pair counts when it is watched, its bot is enabled and the scope of the active version holds it.
func TradedStrategies(ctx context.Context, q strategy.Querier, vals map[string]any) (map[string]strategy.Active, map[string][]string, error) {
	lk := strategy.Store{Q: q}
	active, pairs := map[string]strategy.Active{}, map[string][]string{}
	for _, gran := range scheduler.Granularities(vals) {
		for _, inst := range slices.Concat(scheduler.Watched(vals, gran), scheduler.AlpacaBots(vals, gran)) {
			bot, err := strategy.ResolveBotFor(ctx, vals, inst, gran, lk)
			if err != nil {
				return nil, nil, err
			}
			if !bot.Enabled {
				continue
			}
			act, ok, err := strategy.ResolvedStrategy(ctx, lk, bot)
			if err != nil {
				return nil, nil, err
			}
			if ok && act.InScope(inst, gran) {
				active[act.Name] = act
				pairs[act.Name] = append(pairs[act.Name], inst+"|"+gran)
			}
		}
	}
	return active, pairs, nil
}

// lastEntry returns the newest earlier entry of the version and its review, or false for a new version. earlier is
// newest first.
func lastEntry(earlier []Review, name string, version int) (Review, ReviewEntry, bool) {
	for _, r := range earlier {
		for _, e := range r.Entries {
			if e.Name == name && e.Version == version {
				return r, e, true
			}
		}
	}
	return Review{}, ReviewEntry{}, false
}

// lastDecision returns the decision in the newest earlier entry of the version, or nil when a balance reset followed it.
func lastDecision(earlier []Review, reset *time.Time, name string, version int) *Decision {
	r, e, ok := lastEntry(earlier, name, version)
	if !ok || (r.Reset == nil) != (reset == nil) || reset != nil && !r.Reset.Equal(*reset) {
		return nil
	}
	return e.Decision
}

// decide returns a new decision when row has reached a checkpoint after prev and has a comparison, else prev.
func decide(row ScoreRow, prev *Decision) *Decision {
	reached := 0
	for _, c := range checkpoints {
		if row.Days >= c {
			reached = c
		}
	}
	if reached == 0 || row.Baseline == nil || prev != nil && prev.Checkpoint >= reached {
		return prev
	}
	return &Decision{Checkpoint: reached, Days: row.Days, MeanR: *row.MeanR, ExcessR: row.Baseline.ExcessR, ExcessRInterval: row.Baseline.excessR99}
}

// verdict applies the rule to the deciding numbers. Without a decision the caller names the missing part.
func (d *Decision) verdict() (verdict, reason string) {
	switch {
	case d == nil:
		return TooEarly, ""
	case d.ExcessRInterval[1] < 0:
		verdict, reason = Retire, "The trades did worse than random entries. This is a proposal, and the bot continues."
	case d.ExcessRInterval[0] > 0 && d.MeanR > 0:
		verdict, reason = Keep, "The trades did better than random entries and made a profit after costs. The strategy continues on paper unchanged."
	case d.ExcessRInterval[0] > 0:
		verdict, reason = Watch, "The trades did better than random entries, but they made no profit after costs."
	default:
		verdict, reason = Watch, "The trades show no clear difference from random entries."
	}
	if d.Checkpoint == checkpoints[len(checkpoints)-1] {
		reason += " This was the last decision for this version."
	}
	return verdict, reason
}
