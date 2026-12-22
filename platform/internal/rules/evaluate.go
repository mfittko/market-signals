package rules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const (
	summaryBars = 1441 // a full UTC day of M1 bars and one earlier bar, which shows that the day is complete
	staleBars   = 3    // the stale limit of the alert dispatcher
	hookLimit   = 5 * time.Second
	waiting     = "waiting for data"
	shortStore  = "the impulse volume window is longer than the stored history"
	fired       = "fired" // the stored reason of a once rule that ended by its fire; List returns it as the state
)

// Hook evaluates the active rules of watched pairs on completed stored bars, whoever owns the alerts. It stores their
// fires, and queues a message for each new one while Go owns the alerts. It ends after hookLimit, so the later hooks
// keep most of the cycle deadline.
func Hook(d *sql.DB) scheduler.Hook { return hook(d, hookLimit) }

func hook(d *sql.DB, limit time.Duration) scheduler.Hook {
	return scheduler.Hook{Name: "rules", Run: func(ctx context.Context, c scheduler.Cycle) error {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		cfg, err := settings.Load(ctx, d)
		if err != nil {
			return err
		}
		active, err := activeInstruments(ctx, d, c)
		if err != nil || len(active) == 0 {
			return err // a cycle without an active rule takes no write lock
		}
		bar, err := domain.GranularityDuration(c.Granularity)
		if err != nil {
			return err
		}
		var errs []error
		for _, inst := range scheduler.Watched(cfg.Values, c.Granularity) {
			if !slices.Contains(active, inst) {
				continue
			}
			if err := ctx.Err(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", inst, err))
				break
			}
			if err := bounded(ctx, func() error { return evaluate(ctx, d, inst, c, bar) }); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", inst, err))
			}
		}
		return errors.Join(errs...)
	}}
}

// bounded returns when fn returns or ctx ends, and turns a panic of fn into its error. db.Write waits for the lock
// without regard to ctx, so a blocked fn stays behind until it gets the lock. An evaluation that has not started its
// commit when ctx ends writes nothing.
func bounded(ctx context.Context, fn func() error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func activeInstruments(ctx context.Context, d *sql.DB, c scheduler.Cycle) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT instrument FROM alert_rules
		WHERE timeframe = ? AND NOT muted AND expires_at > ?`, c.Granularity, db.TS(c.At))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var inst string
		if err := rows.Scan(&inst); err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

// activeRule is a rule with its evaluation state, which evaluate changes and writes back.
type activeRule struct {
	id int64
	domain.Rule
	evaluatedTo time.Time
	lastFire    sql.NullTime
	reason      string
	ended       bool // a once rule that fired
}

// evaluate runs the active rules of inst in one write transaction, so an edit, a mute or a delete is either complete
// before it or starts after it. It reads the settings in that transaction too, so a fire follows the owner and the
// Pushover flag at its commit.
func evaluate(ctx context.Context, d *sql.DB, inst string, c scheduler.Cycle, bar time.Duration) error {
	var unreadable error // joined after the commit, so it does not roll back the other rules
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		var active []*activeRule
		var err error
		if active, unreadable, err = activeRules(ctx, tx, inst, c); err != nil || len(active) == 0 {
			return err
		}
		cfg, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		cs, err := marketdata.Through(ctx, tx, inst, c.Granularity, c.Start.Add(-bar), summaryBars+staleBars-1)
		if err != nil {
			return err
		}
		for i, candle := range cs {
			if candle.Time.Before(c.At.Add(-staleBars * bar)) {
				continue
			}
			var in *inputs // one per bar, shared by its rules
			for _, r := range active {
				if r.ended || !candle.Time.Add(bar).After(r.evaluatedTo) {
					continue
				}
				if in == nil {
					if in, err = inputsAt(ctx, tx, cfg.Values, inst, c.Granularity, cs[:i+1]); err != nil {
						return err
					}
				}
				if err := r.apply(ctx, tx, cfg.Values, in, candle, bar, c.At); err != nil {
					return err
				}
			}
		}
		missing := len(cs) == 0 || !cs[len(cs)-1].Time.Add(2*bar).After(c.Start)
		for _, r := range active {
			switch {
			case missing && !r.ended:
				r.reason = waiting
			case !missing && r.reason == waiting && cs[len(cs)-1].Time.Add(bar).Before(r.evaluatedTo):
				r.reason = "" // the missing bar arrived, but it closed before the rule applies
			}
			if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET evaluated_to = ?, reason = ?, expires_at = ? WHERE id = ?`,
				db.TS(r.evaluatedTo), r.reason, db.TS(r.ExpiresAt), r.id); err != nil {
				return err
			}
		}
		return nil
	})
	return errors.Join(err, unreadable)
}

// activeRules returns the readable active rules of inst in id order, and one joined error for the unreadable ones.
func activeRules(ctx context.Context, tx *sql.Tx, inst string, c scheduler.Cycle) (active []*activeRule, unreadable, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.version, r.instrument, r.timeframe, r.conditions, r.cooldown_bars,
		r.mode, r.expires_at, r.evaluated_to, r.reason, f.bar_time
		FROM alert_rules r LEFT JOIN alert_rule_fires f ON f.rule_id = r.id
			AND f.bar_time = (SELECT max(bar_time) FROM alert_rule_fires WHERE rule_id = r.id)
		WHERE r.instrument = ? AND r.timeframe = ? AND NOT r.muted AND r.expires_at > ?
		ORDER BY r.id`, inst, c.Granularity, db.TS(c.At))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r activeRule
		var conditions []byte
		err := rows.Scan(&r.id, &r.Version, &r.Instrument, &r.Timeframe, &conditions, &r.CooldownBars,
			&r.Mode, &r.ExpiresAt, &r.evaluatedTo, &r.reason, &r.lastFire)
		if err == nil {
			err = json.Unmarshal(conditions, &r.Conditions)
		}
		if err != nil {
			unreadable = errors.Join(unreadable, fmt.Errorf("rule %d: %w", r.id, err))
			continue
		}
		active = append(active, &r)
	}
	return active, unreadable, rows.Err()
}

// apply evaluates r on candle, the last bar of in, stores a fire and queues the message of a new one.
func (r *activeRule) apply(ctx context.Context, tx *sql.Tx, values map[string]any, in *inputs, candle marketdata.Candle, bar time.Duration, at time.Time) error {
	res := r.Evaluate(in.bars, len(in.bars)-1, in.summary, in.flips, in.impulses)
	// A rule with an event condition waits for the full signal window: on a shorter one WindowFlips returns nothing and
	// BotImpulse can still return an impulse.
	if res.Reason == "" && !in.fullWindow && slices.ContainsFunc(r.Conditions, func(c domain.Condition) bool {
		return c.Kind == "fresh_flip" || c.Kind == "impulse"
	}) {
		res = domain.RuleResult{Reason: waiting}
	}
	if res.Reason == "" && in.shortStore && slices.ContainsFunc(r.Conditions, func(c domain.Condition) bool { return c.Kind == "impulse" }) {
		res.Reason = shortStore
	}
	r.evaluatedTo, r.reason = candle.Time.Add(bar), res.Reason
	if !res.Fired {
		return nil
	}
	// Evaluate passed Rule.Check, so the cooldown is inside the limit that keeps this product from overflowing.
	if r.Mode == "repeat" && r.lastFire.Valid && candle.Time.Sub(r.lastFire.Time) <= time.Duration(r.CooldownBars)*bar {
		return nil
	}
	if r.Mode == "once" {
		r.ExpiresAt, r.ended, r.reason = at, true, fired
	}
	r.lastFire = sql.NullTime{Time: candle.Time, Valid: true}
	// A clock that moved back can put evaluated_to before a bar that already fired. That fire is never queued again.
	stored, err := tx.ExecContext(ctx, `INSERT INTO alert_rule_fires (rule_id, bar_time, close) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, r.id, db.TS(candle.Time), candle.Close)
	if err != nil {
		return err
	}
	if n, err := stored.RowsAffected(); err != nil || n == 0 || values[settings.JobOwnerKey("alerts")] != "go" {
		return err
	}
	// The text holds no condition, because a condition can name buy or sell.
	ev := fireEvent(r.id, r.Rule, candle.Time)
	ev.Message = fmt.Sprintf("%s %s alert rule %d fired at close %s", r.Instrument, r.Timeframe, r.id,
		strconv.FormatFloat(candle.Close, 'f', -1, 64))
	base, _ := values["consoleUrl"].(string)
	ev.DeepLink = alert.DeepLink(base, r.Instrument, r.Timeframe, candle.Time, "")
	return alert.Enqueue(ctx, tx, ev)
}

// fireEvent holds the fields that identify the alert of a fire. The rule id in the kind keeps two rules on one bar apart.
func fireEvent(id int64, r domain.Rule, bar time.Time) alert.Event {
	return alert.Event{Kind: fmt.Sprintf("rule-%d", id), Instrument: r.Instrument, Timeframe: r.Timeframe, BarTime: bar}
}

// inputs is what Rule.Evaluate reads for the last bar of bars.
type inputs struct {
	bars       []indicator.Candle
	summary    *indicator.SummaryResult
	flips      []indicator.Flip
	impulses   []indicator.Impulse
	fullWindow bool // the store holds the signal window that flips and impulses need
	shortStore bool // impulseVolWindow needs more bars than the store holds, so BotImpulse finds no impulse
}

func inputsAt(ctx context.Context, tx *sql.Tx, values map[string]any, inst, gran string, cs []marketdata.Candle) (*inputs, error) {
	window := cs[max(0, len(cs)-marketdata.SignalWindow):]
	cs = cs[max(0, len(cs)-summaryBars):]
	in := &inputs{bars: marketdata.IndicatorCandles(cs), fullWindow: len(window) == marketdata.SignalWindow}
	in.summary = preciseSummary(in.bars)
	if in.summary != nil && !cs[0].Time.Before(cs[len(cs)-1].Time.Truncate(24*time.Hour)) {
		in.summary.VWAP = 0 // the start of the UTC day can be missing; Evaluate waits without a positive VWAP
	}
	var err error
	if in.flips, _, err = alert.WindowFlips(window, 0); err != nil {
		return nil, err
	}
	hit, err := alert.BotImpulse(ctx, tx, values, inst, gran, window, nil)
	if err != nil {
		return nil, err
	}
	if hit != nil {
		in.impulses = []indicator.Impulse{*hit}
	} else if period, _ := values["impulseVolWindow"].(float64); in.fullWindow && period > marketdata.SignalWindow-2 {
		// BotImpulse averages the period bars before the last two and returns nil when the store holds fewer.
		err = tx.QueryRowContext(ctx, `SELECT count(*) < ? FROM (SELECT 1 FROM candles
			WHERE instrument = ? AND granularity = ? AND time < ? LIMIT ?)`,
			int64(period), inst, gran, db.TS(window[len(window)-2].Time), int64(period)).Scan(&in.shortStore)
	}
	return in, err
}

// preciseSummary is indicator.Summary with unrounded values in the fields that Rule.Evaluate compares. The rounded
// ATR of an FX pair on M1 can be 0, and a rounded ratio of 1.496 passes as 1.5. All bars are completed.
func preciseSummary(bars []indicator.Candle) *indicator.SummaryResult {
	s := indicator.Summary(bars)
	if s == nil {
		return nil
	}
	last := len(bars) - 1
	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.Close
	}
	s.ATR14 = indicator.ATR(bars, 14)[last]
	s.RSI14 = indicator.RSI(closes, 14)[last]
	s.VWAP = indicator.VWAP(bars)[last]
	s.EMA.EMA20 = indicator.EMA(closes, 20)[last]
	if s.EMA.EMA50 != nil {
		*s.EMA.EMA50 = indicator.EMA(closes, 50)[last]
	}
	if s.EMA.EMA200 != nil {
		*s.EMA.EMA200 = indicator.EMA(closes, 200)[last]
	}
	if s.Volume.Ratio20 != nil {
		*s.Volume.Ratio20, _ = indicator.VolumeRatio(bars, 20)
	}
	if s.Extremes.HighATR != nil { // nil without a positive ATR
		*s.Extremes.HighATR = (s.Extremes.High - s.Close) / s.ATR14
		s.Extremes.LowATR = (s.Close - s.Extremes.Low) / s.ATR14
	}
	return s
}
