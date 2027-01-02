package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// FlipSnapshot is the signal_snapshots row of the flip.
type FlipSnapshot struct {
	Snapshot                         *indicator.Axis
	Verdict                          string
	Model, PromptHash, PromptVersion *string
}

// FlipDecision is the judged outcome of one flip. The hook takes Price, WinRate, Verdict and Reason from Row. It
// stores the flip's instrument, granularity, time, signal and kind from its own detection, and notified from Event.
type FlipDecision struct {
	Row      Signal
	Snapshot *FlipSnapshot            // nil below 30 bars, where the engine records none
	Event    *Event                   // nil when the filter suppresses the flip or the pair is muted
	Render   func(lang string) string // nil when Event is nil; builds the push text in the enqueue transaction
}

// FlipJudge decides the last flip of closed, the closed bars of one pair oldest first. The hook calls it with no
// transaction open.
type FlipJudge func(ctx context.Context, inst, gran string, closed []marketdata.Candle) (FlipDecision, error)

// Notify turns on the hook's notify path. Location is the zone of the impulse message time and must be non-nil.
type Notify struct {
	Judge    FlipJudge
	Location *time.Location
}

// FlipHook records fresh flips and volume impulses of the watched pairs of oanda. It reads
// candles from the store only, so a pair whose last closed bar is not stored yet waits for a later cycle. A pair of
// Alpaca waits only once its last stored bar is more than freshBars bars older than that bar, see closedWindow. Skips
// are logged and return nil. After a store or judge error of one pair the later pairs still run, and the hook returns
// the joined errors with their pair names. An ended context starts no further pair.
//
// A nil n keeps notify off: flips keep their null verdict or duplicate mark, and only muted impulses are stored.
// With n, n.Judge decides each new tradeable flip outside the write lock, and one transaction writes the flip,
// its snapshot, the impulse and the delivery rows of both events, so nothing is pending before the verdict.
func FlipHook(d *sql.DB, log *slog.Logger, n *Notify) scheduler.Hook {
	return flipHook("flips", scheduler.Watched, d, log, n)
}

// alpacaEnd is the end of an AlpacaStep after the in-phase minute of the next bucket. The next cycle can start 14 s later,
// which leaves time for the last write. A regular cycle passes its own deadline 1 s earlier, so health still reports that.
const alpacaEnd = 36 * time.Second

// AlpacaFlipHook is FlipHook for the watched pairs of Alpaca, which have no volume impulse, as an AlpacaStep.
func AlpacaFlipHook(d *sql.DB, log *slog.Logger, n *Notify) scheduler.Hook {
	return AlpacaStep(flipHook("alpaca_flips", scheduler.WatchedAlpaca, d, log, n), log)
}

// AlpacaStep keeps h, a step for the instruments of Alpaca, from delaying oanda. It returns at once for a
// catch-up bucket, whose end is not after the tick time of the cycle, because the current bucket of oanda waits for it.
// In a cycle with a deadline it also ends before the next cycle can start, however late its own cycle started.
func AlpacaStep(h scheduler.Hook, log *slog.Logger) scheduler.Hook {
	run := h.Run
	h.Run = func(ctx context.Context, c scheduler.Cycle) error {
		if !c.End.After(c.At) {
			log.Info(h.Name+" skips a catch-up bucket", "granularity", c.Granularity, "bucket", c.Bucket)
			return nil
		}
		_, limited := ctx.Deadline()
		if next, ok := scheduler.InPhase(c.Bucket+1, c.Minutes); ok && limited {
			end := next.Add(alpacaEnd)
			if !end.After(time.Now()) {
				log.Info(h.Name+" has no time left before the next cycle", "granularity", c.Granularity, "bucket", c.Bucket)
				return nil
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, end)
			defer cancel()
		}
		return run(ctx, c)
	}
	return h
}

func flipHook(name string, watched func(vals map[string]any, gran string) []string, d *sql.DB, log *slog.Logger, n *Notify) scheduler.Hook {
	return scheduler.Hook{Name: name, Run: func(ctx context.Context, c scheduler.Cycle) error {
		if n != nil && (n.Judge == nil || n.Location == nil) {
			return errors.New("flip hook notify needs a judge and a location")
		}
		snap, err := settings.Load(ctx, d)
		if err != nil {
			return err
		}
		bar, err := domain.GranularityDuration(c.Granularity)
		if err != nil {
			log.Warn("flip hook skips an unknown granularity", "granularity", c.Granularity, "err", err)
			return nil
		}
		fresh := FreshBars(snap.Values)
		var errs []error
		for _, inst := range watched(snap.Values, c.Granularity) {
			if err := ctx.Err(); err != nil {
				errs = append(errs, fmt.Errorf("%s|%s: %w", inst, c.Granularity, err))
				break
			}
			if err := recordSignals(ctx, d, log, n, inst, c.Granularity, bar, fresh, c.Start); err != nil {
				errs = append(errs, fmt.Errorf("%s|%s: %w", inst, c.Granularity, err))
			}
		}
		return errors.Join(errs...)
	}}
}

// FreshBars is the newest bar age, in bars, at which a flip still counts as fresh: the freshBars setting, else 1.
func FreshBars(values map[string]any) int {
	if v, ok := values["freshBars"].(float64); ok {
		return int(v)
	}
	return 1
}

// pairMuted reports that mutedPairs stops the flip and impulse messages of exactly this pair. A value that is no string
// mutes nothing. Every other message of the pair is still sent.
func pairMuted(values map[string]any, inst, gran string) bool {
	csv, _ := values["mutedPairs"].(string)
	return settings.PairSet(csv)[inst+"|"+gran]
}

// flipCandidate is the fresh last flip of a pair's window.
type flipCandidate struct {
	f       indicator.Flip
	at      time.Time
	winRate *float64
	reason  string     // the no-trade reason at the flip bar; "" when tradeable
	stored  bool       // the flip bar already has a flip row: already processed
	near    *time.Time // a stored flip of the same direction within three bars; set only for a new tradeable flip
}

// verdictDue reports a new tradeable flip that is no re-detection, the one case the judge decides.
func (c *flipCandidate) verdictDue() bool { return !c.stored && c.reason == "" && c.near == nil }

// errDecisionDropped rolls back a commit pass whose new tradeable flip has no matching decision from the read pass.
var errDecisionDropped = errors.New("flip decision no longer matches the flip")

func recordSignals(ctx context.Context, d *sql.DB, log *slog.Logger, n *Notify, inst, gran string, bar time.Duration, fresh int, start time.Time) error {
	err := recordPass(ctx, d, log, n, inst, gran, bar, fresh, start, true)
	if errors.Is(err, errDecisionDropped) {
		// A repair moved the flip after the read pass, or the flip appeared after it. Judge it once more, so the flip
		// and the impulse of its bar commit together with the real flip-sent result.
		log.Info("flip hook judges a flip again that changed after the read pass", "instrument", inst, "granularity", gran)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// The first judge outlasted the cycle deadline. The retry runs detached from the cycle, so a stop no longer
			// reaches it; the judge and the commit are each bounded at 5 s.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
		}
		err = recordPass(ctx, d, log, n, inst, gran, bar, fresh, start, false)
	}
	return err
}

// recordPass runs the read pass, the judge and the commit pass once. With retry, a dropped decision rolls the commit
// pass back and returns errDecisionDropped; without it, the pass drops the decision and commits the rest.
func recordPass(ctx context.Context, d *sql.DB, log *slog.Logger, n *Notify, inst, gran string, bar time.Duration, fresh int, start time.Time, retry bool) error {
	var judged *FlipDecision
	if n != nil {
		var err error
		if judged, err = judgeFlip(ctx, d, log, n, inst, gran, bar, fresh, start); err != nil {
			return err
		}
		if judged != nil {
			// A cancel stops the commit. A deadline still commits the fail-open verdict, bounded at 5 s.
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			ctx = detached
		}
	}
	var c *flipCandidate
	inserted := false
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		// The removal of an instrument deletes its bars with it, so one that went away during the judge has no window here
		// and gets no row.
		values, cs, err := closedWindow(ctx, tx, log, inst, gran, bar, start)
		if err != nil || cs == nil {
			return err
		}
		if judged != nil && judged.Event != nil {
			lang := say.Language(values)
			if judged.Render != nil {
				judged.Event.Message = judged.Render(lang)
			}
			judged.Event.Language = lang
		}
		if c, err = freshFlip(ctx, tx, inst, gran, bar, fresh, values, cs); err != nil {
			return err
		}
		sent := false
		switch {
		case c == nil || c.stored:
		case n != nil && c.verdictDue():
			if judged == nil || !judged.Row.Time.Equal(c.at) || judged.Row.Signal != c.f.Signal || !judged.matches(inst, gran, c.at) {
				if retry {
					return errDecisionDropped
				}
				// The flip changed again after the second read pass. A later cycle judges it while it is still fresh.
				log.Warn("flip hook drops a decision that no longer matches the flip", "instrument", inst, "granularity", gran, "time", c.at)
				break
			}
			if pairMuted(values, inst, gran) {
				judged.Event = nil
			}
			if sent, err = commitFlip(ctx, tx, inst, gran, c, *judged); err != nil {
				return err
			}
			inserted = true
		default:
			if err := markFlip(ctx, tx, inst, gran, c); err != nil {
				return err
			}
			inserted = true
		}
		if settings.NoSignals(inst) {
			return nil // the volume of one exchange does not describe the market, and each opening would be an impulse
		}
		if n == nil {
			return recordMutedImpulse(ctx, tx, inst, gran, values, cs)
		}
		return sendImpulse(ctx, tx, n, inst, gran, values, cs, sent)
	})
	if err == nil && inserted {
		log.Info("flip recorded", "instrument", inst, "granularity", gran, "time", c.at, "signal", c.f.Signal)
	}
	return err
}

// judgeFlip reads the pair in a read transaction, which takes no write lock, and judges its flip when a verdict is
// due. It returns nil when none is due.
func judgeFlip(ctx context.Context, d *sql.DB, log *slog.Logger, n *Notify, inst, gran string, bar time.Duration, fresh int, start time.Time) (*FlipDecision, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // a deferred BEGIN, unlike the immediate write
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	values, cs, err := closedWindow(ctx, tx, log, inst, gran, bar, start)
	if err != nil || cs == nil {
		return nil, err
	}
	c, err := freshFlip(ctx, tx, inst, gran, bar, fresh, values, cs)
	if err != nil || c == nil || !c.verdictDue() {
		return nil, err
	}
	if err := tx.Rollback(); err != nil {
		return nil, err
	}
	dec, err := n.Judge(ctx, inst, gran, cs)
	if err != nil {
		return nil, err
	}
	return &dec, nil
}

// closedWindow loads the settings and the pair's closed bars through the cycle's last bar. It returns no bars while
// the last closed bar is not stored yet. After the close of a session no newer bar comes, so the last stored bar of an
// Alpaca pair can also be up to freshBars bars older than the last closed bar. A later cycle then still handles its flip.
func closedWindow(ctx context.Context, tx *sql.Tx, log *slog.Logger, inst, gran string, bar time.Duration, start time.Time) (map[string]any, []marketdata.Candle, error) {
	// The settings can change between pairs and during a judge. Read them again in each transaction.
	snap, err := settings.Load(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	// Keep repairs from changing an earlier flip bar between detection and its spread check.
	cs, err := marketdata.Through(ctx, tx, inst, gran, start.Add(-bar), marketdata.SignalWindow)
	if err != nil {
		return nil, nil, err
	}
	oldest := time.Duration(1) // in whole bars before start; a product with freshBars can overflow
	if settings.NoSignals(inst) {
		oldest += time.Duration(FreshBars(snap.Values))
	}
	if len(cs) == 0 || start.Sub(cs[len(cs)-1].Time)/bar > oldest {
		log.Debug("flip hook skips a pair without its last closed bar", "instrument", inst, "granularity", gran, "bars", len(cs))
		return nil, nil, nil
	}
	return snap.Values, cs, nil
}

// WindowFlips returns the Supertrend (10, 3) flips of a full signal window cs, and whether the newest flip is at most
// fresh bars old. A window shorter than marketdata.SignalWindow has no flips.
func WindowFlips(cs []marketdata.Candle, fresh int) ([]indicator.Flip, bool, error) {
	if len(cs) != marketdata.SignalWindow {
		return nil, false, nil
	}
	candles := marketdata.IndicatorCandles(cs)
	st, err := indicator.Supertrend(candles, 10, 3)
	if err != nil {
		return nil, false, err
	}
	flips := indicator.Flips(candles, st)
	n := len(flips)
	return flips, n > 0 && len(cs)-1-flips[n-1].Index <= fresh, nil
}

// FreshInTime reports whether a flip at the bar time at is at most fresh timeframes older than the newest bar. The bars of an
// instrument with sessions have gaps, and a flip of the last session is no news in the next one. For an instrument of oanda
// only the count of bars matters, so it is always true.
func FreshInTime(inst string, newest, at time.Time, bar time.Duration, fresh int) bool {
	return !settings.NoSignals(inst) || newest.Sub(at)/bar <= time.Duration(fresh)
}

// freshFlip returns the last flip of a full window when it is at most fresh bars old, also in time, or nil.
func freshFlip(ctx context.Context, tx *sql.Tx, inst, gran string, bar time.Duration, fresh int, values map[string]any, cs []marketdata.Candle) (*flipCandidate, error) {
	flips, ok, err := WindowFlips(cs, fresh)
	if err != nil || !ok {
		return nil, err
	}
	c := &flipCandidate{f: flips[len(flips)-1], winRate: indicator.WinRate(flips)}
	c.at = cs[c.f.Index].Time
	if !FreshInTime(inst, cs[len(cs)-1].Time, c.at, bar, fresh) {
		return nil, nil
	}
	through := cs
	if c.f.Index != len(cs)-1 {
		if through, err = marketdata.Through(ctx, tx, inst, gran, c.at, marketdata.SignalWindow); err != nil {
			return nil, err
		}
	}
	c.reason = marketdata.NoTradeReason(values, inst, gran, c.at, through)
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM signals WHERE instrument = $1 AND granularity = $2
		AND time = $3 AND kind = 'supertrend-flip')`, inst, gran, db.TS(c.at)).Scan(&c.stored); err != nil || c.stored || c.reason != "" {
		return c, err
	}
	// the engine's newest 10 flips before its insert, so this bar is left out
	rows, err := tx.QueryContext(ctx, `SELECT time, signal FROM signals WHERE instrument = $1 AND granularity = $2
		AND kind = 'supertrend-flip' AND time != $3 ORDER BY time DESC LIMIT 10`, inst, gran, db.TS(c.at))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t time.Time
		var sig string
		if err := rows.Scan(&t, &sig); err != nil {
			return nil, err
		}
		if c.near == nil && sig == c.f.Signal && t.Sub(c.at).Abs() <= 3*bar {
			c.near = &t
		}
	}
	return c, rows.Err()
}

// markFlip records a flip that gets no verdict: muted by the no-trade gate, a re-detection, or any new flip with
// notify off.
func markFlip(ctx context.Context, tx *sql.Tx, inst, gran string, c *flipCandidate) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, win_rate, verdict, reason)
		VALUES ($1, $2, $3, 'supertrend-flip', $4, $5, $6, CASE WHEN $7 != '' THEN 'muted' END, NULLIF($7,''))`,
		inst, gran, db.TS(c.at), c.f.Signal, c.f.Price, c.winRate, c.reason); err != nil || c.near == nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE signals SET verdict = 'duplicate', reason = $1, notified = 0
		WHERE instrument = $2 AND granularity = $3 AND time = $4 AND kind = 'supertrend-flip'`,
		"re-detection of "+c.near.UTC().Format(marketdata.EngineTime), inst, gran, db.TS(c.at))
	return err
}

// matches reports whether the decision's event, when present, is the flip alert of inst, gran and bar at.
func (dec FlipDecision) matches(inst, gran string, at time.Time) bool {
	e := dec.Event
	return e == nil || e.Instrument == inst && e.Timeframe == gran && e.Kind == "supertrend-flip" && e.BarTime.Equal(at)
}

// commitFlip writes the judged flip c, its snapshot and the delivery rows of its event. The row's identity comes
// from c. It reports whether it enqueued the event. notified=1 means the event went to Enqueue; a failed delivery
// keeps it, as the engine keeps it after a failed push.
func commitFlip(ctx context.Context, tx *sql.Tx, inst, gran string, c *flipCandidate, dec FlipDecision) (bool, error) {
	r := dec.Row
	if _, err := tx.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, win_rate, verdict, reason, notified)
		VALUES ($1, $2, $3, 'supertrend-flip', $4, $5, $6, $7, $8, $9)`,
		inst, gran, db.TS(c.at), c.f.Signal, r.Price, r.WinRate, r.Verdict, r.Reason, dec.Event != nil); err != nil {
		return false, err
	}
	if s := dec.Snapshot; s != nil && s.Snapshot != nil {
		body, err := json.Marshal(s.Snapshot)
		if err != nil {
			return false, err
		}
		// context stays null: the engine fills it from a headline fetch, which the cycle does not make.
		if _, err := tx.ExecContext(ctx, `INSERT INTO signal_snapshots (instrument, granularity, time, schema_version, snapshot,
			filter_verdict, filter_model, filter_prompt_hash, filter_prompt_version) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT DO NOTHING`, inst, gran, db.TS(c.at), s.Snapshot.SchemaVersion, string(body),
			s.Verdict, s.Model, s.PromptHash, s.PromptVersion); err != nil {
			return false, err
		}
	}
	if dec.Event == nil {
		return false, nil
	}
	return true, Enqueue(ctx, tx, *dec.Event)
}
