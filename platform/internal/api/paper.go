package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// paperClose aligns the last full bar to the scheduler's Unix epoch grid.
func paperClose(start time.Time, bar time.Duration) time.Time {
	seconds := int64(bar / time.Second)
	remainder := start.Unix() % seconds
	if remainder < 0 {
		remainder += seconds
	}
	return time.Unix(start.Unix()-remainder, 0).UTC()
}

// ExpectedPaperBars projects the supplied cycle starts through the inclusive
// cutoff. Keep the original schedule and delay after close for retries. Pass
// combined results to DecisionBacklog to reject conflicting deadlines.
func ExpectedPaperBars(instrument, granularity string, schedule []scheduler.Cycle, through time.Time, afterClose time.Duration) ([]queue.ExpectedPaperBar, error) {
	bar, err := domain.GranularityDuration(granularity)
	if err != nil {
		return nil, err
	}
	if afterClose < 0 || through.IsZero() {
		return nil, errors.New("invalid paper deadline rule or cutoff")
	}
	var bars []queue.ExpectedPaperBar
	seen := make(map[time.Time]bool)
	for _, c := range schedule {
		if c.Granularity != granularity || c.Start.After(through) {
			continue
		}
		if c.Start.IsZero() {
			return nil, errors.New("missing paper cycle start")
		}
		closeAt := paperClose(c.Start, bar)
		if !seen[closeAt] {
			seen[closeAt] = true
			bars = append(bars, queue.ExpectedPaperBar{Instrument: instrument, Granularity: granularity,
				AsOf: closeAt.Add(-bar), Deadline: closeAt.Add(afterClose)})
		}
	}
	return bars, nil
}

// PaperHook selects the last completed bar for one supplied paper event.
// Use one serial runner per granularity. Independent owners can race capture,
// and separate DB handles do not share RunDecision's in-flight coordination.
// A committed decision reuses its frozen observation times. Restore the original
// event on conflict. A crash or rollback before commit can cost another call.
func PaperHook(st *queue.Store, llm *runtime.LLM, event PaperEvent, timeout time.Duration) scheduler.Hook {
	return scheduler.Hook{Name: "paper", Run: func(ctx context.Context, c scheduler.Cycle) error {
		e := event
		if c.Granularity != e.Granularity {
			return nil
		}
		bar, err := domain.GranularityDuration(e.Granularity)
		if err != nil {
			return err
		}
		e.AsOf = paperClose(c.Start, bar).Add(-bar)
		key := queue.PaperDecisionKey(e.Instrument, e.Granularity, e.AsOf)
		var raw []byte
		err = st.DB.QueryRowContext(ctx, "SELECT payload FROM snapshots WHERE idem_key=?", key).Scan(&raw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			cs, readErr := marketdata.Through(ctx, st.DB, e.Instrument, e.Granularity, e.AsOf, 1)
			if readErr != nil {
				return readErr
			}
			if len(cs) == 0 || !cs[0].Time.Equal(e.AsOf) {
				return nil
			}
			// A catch-up bucket can predate our first observation of this bar.
			if e.AvailableAt.IsZero() {
				e.AvailableAt = time.Now()
			}
			raw, err = CapturePaperSnapshot(ctx, st.DB, e)
			if err != nil {
				return err
			}
		case err != nil:
			return err
		case !matchesPaperEvent(raw, e):
			return queue.ErrDigestConflict
		}
		_, err = llm.RunDecision(ctx, st, raw, e.Strategy.Prompt, timeout)
		return err
	}}
}

// botWriteTime is the time a decision record or a booking gets after the model call: the model deadline ends this
// long before the cycle deadline, and a booking runs this long past it.
const botWriteTime = 10 * time.Second

// alpacaModelTime is the shortest time for the model call of an Alpaca bot. A cut-off call stores a hold, which uses the
// flip up, and the slow filter calls of other pairs can come before the bot.
const alpacaModelTime = 30 * time.Second

// botModelFloor is the shortest model deadline botModelTimeout gives.
const botModelFloor = time.Second

// BotHook is the Go paper bot on the cycle runner. It returns at once for a catch-up
// bucket, whose end is not after the tick time of the cycle: the replay of the current bucket judges every missed bar.
// Per watched instrument of oanda in the cycle granularity, in instrument order, it handles the last completed bar in this
// order: an enabled bot entry, the stored bar, the settle (replay, combo mark, kill switch, bot loss limit), no halt and
// no pause of the bot. A disabled combo, also one without an entry, settles the bar while it has an open position; it
// decides and books nothing. A decision the bar of an enabled combo already has is booked again, which repeats nothing.
// Else it requires an event, an active strategy whose scope holds the combo and botModelCalls, then captures the
// snapshot after the settle, decides with at most one model call and books. Each skip is logged with its reason, and so
// is each enabled bot.bots entry of the cycle granularity whose pair is not watched. An error of one pair is logged and
// the later pairs still run; the hook returns the joined errors. skips holds the last skip of
// each pair for the health route. spreadsPath names the spreads file of ResolvePaperTerms. now (nil means time.Now)
// gives the observation times of the snapshot.
func BotHook(st *queue.Store, llm *runtime.LLM, log *slog.Logger, skips *sync.Map, spreadsPath string, timeout time.Duration, now func() time.Time) scheduler.Hook {
	return botHook(false, st, llm, log, skips, spreadsPath, timeout, now)
}

// AlpacaBotHook is BotHook for the instruments of Alpaca, as an alert.AlpacaStep. It also skips the last bar of a session
// after the settle, and it asks no model from alpacaShare of the daily model budget on or with less than alpacaModelTime left.
func AlpacaBotHook(st *queue.Store, llm *runtime.LLM, log *slog.Logger, skips *sync.Map, spreadsPath string, timeout time.Duration, now func() time.Time) scheduler.Hook {
	return alert.AlpacaStep(botHook(true, st, llm, log, skips, spreadsPath, timeout, now), log)
}

// botSkip is the last skip of one pair: the start of the bar and the reason as logged.
type botSkip struct {
	Bar    time.Time `json:"bar"`
	Reason string    `json:"reason"`
}

// keepSkip stores a skip under its pair. A normal reason, or one that the switch of the bot shows, keeps the earlier skip.
func keepSkip(skips *sync.Map, pair string, bar time.Time, reason string) {
	switch reason {
	case "disabled", "no stored bar", "last bar of the session", "no event":
	default:
		skips.Store(pair, botSkip{bar, reason})
	}
}

func botHook(alpaca bool, st *queue.Store, llm *runtime.LLM, log *slog.Logger, skips *sync.Map, spreadsPath string, timeout time.Duration, now func() time.Time) scheduler.Hook {
	if now == nil {
		now = time.Now
	}
	name, watched := "bot", scheduler.Watched
	if alpaca {
		name, watched = "alpaca_bot", scheduler.AlpacaBots
	}
	return scheduler.Hook{Name: name, Run: func(ctx context.Context, c scheduler.Cycle) error {
		snap, err := settings.Load(ctx, st.DB)
		if err != nil {
			return err
		}
		if !c.End.After(c.At) {
			log.Info("bot skips a catch-up bucket", "granularity", c.Granularity, "bucket", c.Bucket)
			return nil
		}
		at := now()
		bar, err := domain.GranularityDuration(c.Granularity)
		if err != nil {
			return err
		}
		asOf := paperClose(c.Start, bar).Add(-bar)
		insts := watched(snap.Values, c.Granularity)
		var errs []error
		for _, inst := range insts {
			b := botCombo{st: st, llm: llm, skips: skips, log: log.With("instrument", inst, "granularity", c.Granularity, "bar", asOf),
				values: snap.Values, instrument: inst, granularity: c.Granularity, asOf: asOf, now: at,
				lastBar: alpaca && marketdata.EndsSession(bar, asOf), alpaca: alpaca}
			if err := b.run(ctx, spreadsPath, timeout); err != nil {
				p := inst + "|" + c.Granularity
				log.Error("bot pair failed", "pair", p, "err", err)
				errs = append(errs, fmt.Errorf("%s: %w", p, err))
			}
		}
		// An enabled combo of this granularity whose pair is not watched never decides; name it each cycle.
		bot, _ := snap.Values["bot"].(map[string]any)
		bots, _ := bot["bots"].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(bots)) {
			e, _ := bots[k].(map[string]any)
			inst, gran, _ := strings.Cut(settings.NormPair(k), "|")
			if e["enabled"] == true && gran == c.Granularity && settings.NoSignals(inst) == alpaca && !slices.Contains(insts, inst) {
				log.Info("bot skips the bar", "reason", "not watched", "instrument", inst, "granularity", gran, "bar", asOf)
				keepSkip(skips, inst+"|"+gran, asOf, "not watched")
			}
		}
		return errors.Join(errs...)
	}}
}

// botModelTimeout caps timeout at the time left before the deadline of ctx minus botWriteTime, and at least
// botModelFloor, so the model call ends first and RunDecision still journals its hold.
func botModelTimeout(ctx context.Context, timeout time.Duration) time.Duration {
	if d, ok := ctx.Deadline(); ok {
		return min(timeout, max(time.Until(d)-botWriteTime, botModelFloor))
	}
	return timeout
}

type botCombo struct {
	st                      *queue.Store
	llm                     *runtime.LLM
	log                     *slog.Logger
	skips                   *sync.Map
	values                  map[string]any
	instrument, granularity string
	asOf, now               time.Time
	lastBar, alpaca         bool // lastBar: the bar ends a session of Alpaca, so nobody can trade at its close any more
}

func (b botCombo) skip(reason string) error {
	b.log.Info("bot skips the bar", "reason", reason)
	keepSkip(b.skips, b.instrument+"|"+b.granularity, b.asOf, reason)
	return nil
}

// paperDecided tells whether the bar has a stored decision.
func paperDecided(ctx context.Context, q strategy.Querier, instrument, granularity string, bar time.Time) (decided bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM snapshots WHERE idem_key=?)", queue.PaperDecisionKey(instrument, granularity, bar)).Scan(&decided)
	return decided, err
}

// paidDecisions tells whether the operator allowed the paid model calls of the bots.
func paidDecisions(values map[string]any) bool { return values[settings.BotModelCalls] == true }

type botPosition struct {
	ID          int64
	Side        string
	Entry, Stop float64
	Target      *float64
}

// openBotPositions lists the open positions of a combo. There can be several, and one without a timeframe belongs to no combo.
func openBotPositions(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, instrument, granularity string) (open []botPosition, err error) {
	rows, err := q.QueryContext(ctx, `SELECT id, side, entry_price, stop, target FROM ledger_positions
		WHERE instrument=? AND granularity=? AND closed_at IS NULL ORDER BY id`, instrument, granularity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p botPosition
		if err := rows.Scan(&p.ID, &p.Side, &p.Entry, &p.Stop, &p.Target); err != nil {
			return nil, err
		}
		open = append(open, p)
	}
	return open, rows.Err()
}

func (b botCombo) run(ctx context.Context, spreadsPath string, timeout time.Duration) error {
	lk := strategy.Store{Q: b.st.DB}
	bot, err := strategy.ResolveBotFor(ctx, b.values, b.instrument, b.granularity, lk)
	if err != nil {
		return err
	}
	if !bot.Enabled {
		// An open position of the combo keeps its stop and target while the combo is disabled.
		open, err := openBotPositions(ctx, b.st.DB, b.instrument, b.granularity)
		if err != nil {
			return err
		}
		if len(open) == 0 {
			return b.skip("disabled")
		}
	}
	cs, err := marketdata.Through(ctx, b.st.DB, b.instrument, b.granularity, b.asOf, 1)
	if err != nil {
		return err
	}
	if len(cs) == 0 || !cs[0].Time.Equal(b.asOf) {
		return b.skip("no stored bar")
	}
	terms, err := queue.ResolvePaperTerms(b.values, bot, b.instrument, cs[0].Close, spreadsPath)
	if err != nil {
		return err
	}
	halted, err := b.st.SettlePaperBar(ctx, b.instrument, b.granularity, b.asOf, terms)
	if err != nil {
		return err
	}
	if !bot.Enabled {
		return b.skip("disabled")
	}
	if halted {
		return b.skip("halted")
	}
	paused, err := ledger.Pauses(ctx, b.st.DB)
	if err != nil {
		return err
	}
	if paused[b.instrument+"|"+b.granularity] != nil {
		return b.skip("paused")
	}
	if b.lastBar {
		return b.skip("last bar of the session")
	}
	// A stored decision of the bar stands as recorded, so a rerun never detects or decides again.
	decided, err := paperDecided(ctx, b.st.DB, b.instrument, b.granularity, b.asOf)
	if err != nil {
		return err
	}
	if !decided {
		e, err := DetectPaperEvent(ctx, b.st.DB, b.values, b.instrument, b.granularity, b.asOf)
		if err != nil {
			return err
		}
		if e.Event == "" {
			return b.skip("no event")
		}
		act, ok, err := strategy.ResolvedStrategy(ctx, lk, bot)
		switch {
		case err != nil:
			return err
		case !ok:
			if bot.StrategyName != nil { // the strategy is archived, missing or has no active version
				b.log = b.log.With("strategy", *bot.StrategyName)
			}
			return b.skip("no strategy assigned to this bot")
		case !act.InScope(b.instrument, b.granularity):
			return b.skip("combo not in active strategy scope")
		case !paidDecisions(b.values):
			return b.skip("paid model calls are off")
		}
		if b.alpaca {
			spent, capUSD, err := spendToday(ctx, b.st.DB, time.Now())
			if err != nil {
				return err
			}
			if spend.CapReached(spent, capUSD*alpacaShare) {
				return b.skip("The daily budget for Alpaca instruments is used up")
			}
			if d, ok := ctx.Deadline(); ok && time.Until(d) < botWriteTime+alpacaModelTime {
				return b.skip("no time left for the model call")
			}
		}
		in, err := marketdata.LookupInstrument(ctx, b.st.DB, b.instrument)
		if err != nil {
			return err
		}
		e.Feed, e.Strategy, e.AvailableAt, e.ResolvedAt = in.Source, act, b.now, b.now
		raw, err := CapturePaperSnapshot(ctx, b.st.DB, e)
		if err != nil {
			return err
		}
		res, err := b.llm.RunDecision(ctx, b.st, raw, act.Prompt, botModelTimeout(ctx, timeout))
		if err != nil {
			return err
		}
		b.log.Info("bot decided", "snapshot", res.SnapshotID)
	}
	// The end of the cycle deadline must not leave a committed decision unbooked: a later bucket decides a later bar.
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botWriteTime)
	defer cancel()
	return b.st.BookPaperDecision(bctx, b.instrument, b.granularity, b.asOf, terms)
}

// DetectPaperEvent reads the bot event of the combo at its stored bar asOf, in the Node order: a fresh flip, else a
// volume impulse, else a review. Event stays "" without one; the caller sets the feed, the times and the strategy.
// Only earlier bot decisions of the combo count, so a rerun of the bar finds its own event again.
// The caller settles the bar with queue.SettlePaperBar before detecting, because the review reads last_mark.
//   - flip: the newest Supertrend (10, 3) flip of the full signal window through asOf, at most alert.FreshBars bars
//     old, also by alert.FreshInTime, that no earlier decision carries by its time or by a flip of the same direction within 3 bars.
//   - impulse: alert.BotImpulse on the same window, with the newest impulse of an earlier decision as the cooldown.
//     A flip takes precedence, and the event still carries the impulse.
//   - review: an open position on the instrument adverse by more than bot.reviewTriggerPct (default 1) at its last mark.
//
// The full window also gives the backtest of its flips.
func DetectPaperEvent(ctx context.Context, d *sql.DB, values map[string]any, instrument, granularity string, asOf time.Time) (PaperEvent, error) {
	bar, err := domain.GranularityDuration(granularity)
	if err != nil {
		return PaperEvent{}, err
	}
	e := PaperEvent{Instrument: instrument, Granularity: granularity, AsOf: asOf.UTC()}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PaperEvent{}, err
	}
	defer tx.Rollback()
	cs, err := marketdata.Through(ctx, tx, instrument, granularity, asOf, marketdata.SignalWindow)
	if err != nil {
		return PaperEvent{}, err
	}
	if len(cs) == 0 || !cs[len(cs)-1].Time.Equal(asOf) {
		return PaperEvent{}, errors.New("missing completed event bar")
	}
	engine := func(t time.Time) string { return t.UTC().Format(marketdata.EngineTime) }
	// The paper keys of the combo from a lower bound up to asOf. Their fixed-width times sort as text, so the
	// unique idem_key index serves the range. A decision carries its flip and impulse at or before its own bar,
	// so each query starts at the oldest bar whose decision can still match.
	earlier := `FROM snapshots WHERE source='engine' AND idem_key >= ? AND idem_key < ?`
	key := func(t time.Time) string { return queue.PaperDecisionKey(instrument, granularity, t) }
	before := key(asOf)
	flips, fresh, err := alert.WindowFlips(cs, alert.FreshBars(values))
	if err != nil {
		return PaperEvent{}, err
	}
	if len(cs) == marketdata.SignalWindow {
		e.Backtest = paperBacktest(flips, cs[len(cs)-1].Close)
		if n := len(flips); fresh && alert.FreshInTime(instrument, asOf, cs[flips[n-1].Index].Time, bar, alert.FreshBars(values)) {
			f, at := flips[n-1], cs[flips[n-1].Index].Time
			var seen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 `+earlier+` AND (payload->>'$.flip.time' = ?
				OR payload->>'$.flip.signal' = ? AND payload->>'$.flip.time' BETWEEN ? AND ?))`,
				key(at.Add(-3*bar)), before, f.Time, f.Signal, engine(at.Add(-3*bar)), engine(at.Add(3*bar))).Scan(&seen); err != nil {
				return PaperEvent{}, err
			}
			if !seen {
				e.Event = "flip"
				e.Flip = map[string]any{"time": f.Time, "signal": f.Signal, "price": f.Price, "barsAgo": len(cs) - 1 - f.Index, "fresh": true}
			}
		}
	}
	// An impulse more than the cooldown before asOf suppresses nothing. A cooldown past the Duration range reads
	// the combo from year 0 on.
	from := key(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC))
	if n := alert.ImpulseCooldownBars(values); n < float64(math.MaxInt64/int64(bar)) {
		from = key(asOf.Add(-time.Duration(n) * bar))
	}
	var last sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT max(payload->>'$.volumeImpulse.time') `+earlier,
		from, before).Scan(&last); err != nil {
		return PaperEvent{}, err
	}
	var history []alert.Signal
	if last.Valid {
		t, err := time.Parse(time.RFC3339Nano, last.String)
		if err != nil {
			return PaperEvent{}, err
		}
		history = []alert.Signal{{Instrument: instrument, Granularity: granularity, Kind: "volume-impulse", Time: t}}
	}
	hit, err := alert.BotImpulse(ctx, tx, values, instrument, granularity, cs, history)
	if err != nil {
		return PaperEvent{}, err
	}
	if hit != nil {
		e.VolumeImpulse = hit
		if e.Event == "" {
			e.Event = "impulse"
		}
	}
	if e.Event != "" {
		return e, nil
	}
	// botLoopConfig in scripts/bot.mjs: a finite reviewTriggerPct > 0, else 1.
	bot, _ := values["bot"].(map[string]any)
	trigger := queue.PositiveOr(bot["reviewTriggerPct"], 1)
	var adverse bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ledger_positions WHERE instrument=? AND closed_at IS NULL
		AND (CASE side WHEN 'long' THEN entry_price-last_mark ELSE last_mark-entry_price END)/entry_price*100 > ?)`,
		instrument, trigger).Scan(&adverse); err != nil {
		return PaperEvent{}, err
	}
	if adverse {
		e.Event = "review"
	}
	return e, nil
}

type backtestTrade struct {
	Signal     string  `json:"signal"`
	EntryTime  string  `json:"entryTime"`
	EntryPrice float64 `json:"entryPrice"`
	ExitPrice  float64 `json:"exitPrice"`
	Open       bool    `json:"open"`
	ReturnPct  float64 `json:"returnPct"`
}

type backtestResult struct {
	Trades         int             `json:"trades"`
	Closed         int             `json:"closed"`
	WinRatePct     *float64        `json:"winRatePct"`
	TotalReturnPct float64         `json:"totalReturnPct"`
	PerTrade       []backtestTrade `json:"perTrade"`
}

// paperBacktest is backtestFlips of scripts/supertrend.mjs: each flip enters at its price and exits at the next
// flip's price; the last trade exits at lastClose and stays open. The win rate is indicator.WinRate.
func paperBacktest(flips []indicator.Flip, lastClose float64) backtestResult {
	r := backtestResult{Trades: len(flips), Closed: max(0, len(flips)-1), WinRatePct: indicator.WinRate(flips), PerTrade: []backtestTrade{}}
	total := 0.0
	for i, f := range flips {
		t := backtestTrade{Signal: f.Signal, EntryTime: f.Time, EntryPrice: f.Price, ExitPrice: lastClose, Open: i == len(flips)-1}
		if !t.Open {
			t.ExitPrice = flips[i+1].Price
		}
		dir := 1.0
		if f.Signal != "buy" {
			dir = -1
		}
		if t.ReturnPct = indicator.ToFixed(dir*(t.ExitPrice-f.Price)/f.Price*100, 3); t.ReturnPct == 0 {
			t.ReturnPct = 0 // JSON writes a negative zero as -0, Node writes 0
		}
		if !t.Open {
			total += t.ReturnPct
		}
		r.PerTrade = append(r.PerTrade, t)
	}
	if r.TotalReturnPct = indicator.ToFixed(total, 3); r.TotalReturnPct == 0 {
		r.TotalReturnPct = 0
	}
	return r
}

// Match the exact JSON keys RunDecision reads, ignoring volatile observation times.
func matchesPaperEvent(raw []byte, e PaperEvent) bool {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&m) != nil {
		return false
	}
	ref, _ := m["engineStrategy"].(map[string]any)
	return m["instrument"] == e.Instrument && m["granularity"] == e.Granularity &&
		m["asOf"] == e.AsOf.UTC().Format(marketdata.EngineTime) && m["feed"] == e.Feed && m["event"] == e.Event &&
		ref["name"] == e.Strategy.Name && ref["dbVersion"] == json.Number(strconv.Itoa(e.Strategy.Version)) &&
		ref["version"] == strategyReference(e.Strategy, e.ResolvedAt)["version"]
}
