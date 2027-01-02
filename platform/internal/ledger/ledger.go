// Package ledger is the Go paper ledger in the control-plane database. Every keyed operation
// (all but Seed) runs in one serial write transaction (db.Write) and records its idempotency key
// with its target position, so a failed operation writes nothing and a repeated key books
// nothing twice. A capped Open that the caps or the cash refuse, an Open whose WatchedPair is not watched, and
// Skip book nothing and journal one skip under their key. The account read takes no row lock: cmd/ledger-import is the only ledger
// writer and holds the stack lock, so no api writes beside it. Seed takes no key: it is
// idempotent through ON CONFLICT DO NOTHING on the single account row. The money rules follow
// the Node ledger in scripts/portfolio.mjs.
package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/fill"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

var (
	ErrNoKey     = errors.New("ledger: idempotency key required")
	ErrNoAccount = errors.New("ledger: no account (run Seed first)")
	ErrHalted    = errors.New("ledger: account halted")
	ErrInvalid   = errors.New("ledger: invalid input")
	ErrClosed    = errors.New("ledger: position already closed")
	// ErrSide is a stop or target on the wrong side of the entry. It also matches ErrInvalid.
	ErrSide = fmt.Errorf("%w: stop or target on the wrong side of the entry", ErrInvalid)
	// ErrRefused is an open that booked nothing and journaled its reason as a skip.
	ErrRefused = errors.New("ledger: open refused")
)

// beforeCommit runs after an operation's writes and before its commit. Tests set it to inject an error.
var beforeCommit func(op string) error

func commitHook(op string) error {
	if beforeCommit == nil {
		return nil
	}
	return beforeCommit(op)
}

// OpenInput is one position request. RiskPct, AllocationPct and MaxPositions are optional caps, where zero
// means no cap. With any cap set, Open sizes the notional down as openPosition in scripts/portfolio.mjs does
// and books a refusal as one skip journal entry. A non-empty WatchedPair, in the form of settings.NormPair, makes
// Open refuse the position in the same way when the settings do not watch that pair.
type OpenInput struct {
	Instrument, Side                                    string
	Notional, Price, Spread, Leverage, Commission, Stop float64
	Target                                              *float64
	Granularity                                         *string
	RiskPct, AllocationPct                              float64
	MaxPositions                                        int
	WatchedPair                                         string
}

func (in OpenInput) capped() bool {
	return in.RiskPct > 0 || in.AllocationPct > 0 || in.MaxPositions > 0
}

// Bar is the part of one candle that fill.Check reads.
type Bar struct {
	Time            time.Time
	Open, High, Low float64
}

type position struct {
	id                                                       int64
	instrument, side                                         string
	notional, units, entry, leverage, margin, stop, lastMark float64
	target                                                   *float64
	entryTime                                                time.Time
	granularity                                              *string
	closed                                                   bool
}

// unrealized is the profit of p at mark; commission is charged once, at open.
func unrealized(side string, entry, units, mark float64) float64 {
	if side == "long" {
		return (mark - entry) * units
	}
	return (entry - mark) * units
}

// EntryPrice is the ledger's entry rule: a long pays the spread above the price, a short below it.
func EntryPrice(side string, price, spread float64) float64 {
	if side == "short" {
		return price - spread
	}
	return price + spread
}

func positive(v float64) bool { return v > 0 && !math.IsInf(v, 1) }

func invalid(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }

// errNoTime refuses a zero operation time, which would book rows dated 0001-01-01.
var errNoTime = invalid("operation time required")

// Seed creates the account with startingBalance when it does not exist yet.
func Seed(ctx context.Context, d *sql.DB, startingBalance float64, at time.Time) error {
	if !positive(startingBalance) {
		return invalid("starting balance must be > 0")
	}
	if at.IsZero() {
		return errNoTime
	}
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO ledger_account (id, starting_balance, cash, created_at) VALUES (1, $1, $1, $2)
			ON CONFLICT DO NOTHING`, startingBalance, db.TS(at))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := journal(ctx, tx, at, "init", nil, "", "", map[string]any{"startingBalance": startingBalance}); err != nil {
				return err
			}
		}
		return commitHook("seed")
	})
}

// run applies body once per idempotency key. A known key replays the stored position id and writes nothing.
// The key is bound to op and target (the requested position, nil for account-wide ops); a replay for another
// op or target is refused.
func run(ctx context.Context, d *sql.DB, op, key string, target *int64, body func(tx *sql.Tx, halted bool) (*int64, error)) (*int64, error) {
	if strings.TrimSpace(key) == "" {
		return nil, ErrNoKey
	}
	var out *int64
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		var halted bool
		err := tx.QueryRowContext(ctx, `SELECT halted FROM ledger_account WHERE id = 1`).Scan(&halted)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoAccount
		} else if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO ledger_requests (idempotency_key, op, target_id) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING RETURNING true`, key, op, target).Scan(new(bool))
		if errors.Is(err, sql.ErrNoRows) {
			var stored string
			var storedTarget *int64
			if err := tx.QueryRowContext(ctx, `SELECT op, target_id, position_id FROM ledger_requests WHERE idempotency_key = $1`, key).Scan(&stored, &storedTarget, &out); err != nil {
				return err
			}
			if stored != op {
				return invalid(fmt.Sprintf("idempotency key %q was used for %s", key, stored))
			}
			if (storedTarget == nil) != (target == nil) || (target != nil && *storedTarget != *target) {
				return invalid(fmt.Sprintf("idempotency key %q was used for another position", key))
			}
			return nil
		} else if err != nil {
			return err
		}
		if out, err = body(tx, halted); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ledger_requests SET position_id = $2 WHERE idempotency_key = $1`, key, out); err != nil {
			return err
		}
		return commitHook(op)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Validate checks entry terms before a caller commits any preceding ledger operations.
func (in OpenInput) Validate(at time.Time) error {
	switch {
	case strings.TrimSpace(in.Instrument) == "":
		return invalid("instrument required")
	case in.Side != "long" && in.Side != "short":
		return invalid("side must be long|short")
	case !positive(in.Notional) || !positive(in.Price):
		return invalid("notional and price must be > 0")
	case !positive(in.Leverage):
		return invalid("leverage must be > 0")
	case !positive(in.Stop) || (in.Target != nil && !positive(*in.Target)):
		return invalid("stop must be > 0, and target when set")
	case !(in.Spread >= 0) || math.IsInf(in.Spread, 1) || !(in.Commission >= 0) || math.IsInf(in.Commission, 1):
		return invalid("spread and commission must be >= 0")
	case !(in.Spread < in.Price):
		return invalid("spread must be below the price")
	case !(in.RiskPct >= 0) || math.IsInf(in.RiskPct, 1) || !(in.AllocationPct >= 0) || math.IsInf(in.AllocationPct, 1) || in.MaxPositions < 0:
		return invalid("caps must be >= 0")
	case at.IsZero():
		return errNoTime
	// The side rules come last, so ErrSide always means valid terms with a misplaced stop or target.
	case in.Side == "long" && (!(in.Stop < in.Price) || (in.Target != nil && !(*in.Target > in.Price))),
		in.Side == "short" && (!(in.Stop > in.Price) || (in.Target != nil && !(*in.Target < in.Price))):
		return fmt.Errorf("%w: stop and target must be on the loss and profit side of the price", ErrSide)
	// The entry bar is judged with the entry as its open, so a target at or before the entry would gap-fill at once.
	case in.Target != nil && (in.Side == "long" && !(*in.Target > in.Price+in.Spread) ||
		in.Side == "short" && !(*in.Target < in.Price-in.Spread)):
		return fmt.Errorf("%w: target must lie beyond the entry price after spread", ErrSide)
	}
	return nil
}

// Open books a position and returns its id. A replayed key returns the same id. A capped open that the
// caps or the cash refuse, and any open whose WatchedPair is not watched, books nothing, journals one skip under key
// and returns ErrRefused, also on replay.
func Open(ctx context.Context, d *sql.DB, key string, in OpenInput, at time.Time) (int64, error) {
	if err := in.Validate(at); err != nil {
		return 0, err
	}
	instrument := strings.TrimSpace(in.Instrument)
	id, err := run(ctx, d, "open", key, nil, func(tx *sql.Tx, halted bool) (*int64, error) {
		if halted {
			return nil, ErrHalted
		}
		refuse := func(reason string) (*int64, error) {
			return nil, journal(ctx, tx, at, "skip", nil, reason, key, map[string]any{
				"instrument": instrument, "side": in.Side, "requestedNotional": in.Notional})
		}
		if in.WatchedPair != "" {
			snap, err := settings.Load(ctx, tx)
			if err != nil {
				return nil, err
			}
			if !settings.WatchedPairs(snap.Values)[in.WatchedPair] {
				return refuse(fmt.Sprintf("the pair %s is not watched any more", in.WatchedPair))
			}
		}
		notional, refusal := in.Notional, ""
		if in.capped() {
			var err error
			if notional, refusal, _, err = sizeIn(ctx, tx, instrument, in); err != nil {
				return nil, err
			}
		}
		margin := notional / in.Leverage
		if refusal == "" {
			res, err := tx.ExecContext(ctx, `UPDATE ledger_account SET cash = cash - $1 WHERE id = 1 AND cash >= $1`, margin+in.Commission)
			if err != nil {
				return nil, err
			}
			if n, err := res.RowsAffected(); err != nil {
				return nil, err
			} else if n == 0 {
				refusal = "insufficient cash for margin + commission"
			}
		}
		if refusal != "" {
			if !in.capped() {
				return nil, invalid(refusal)
			}
			return refuse(refusal)
		}
		entry := EntryPrice(in.Side, in.Price, in.Spread)
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO ledger_positions (instrument, side, notional, units, entry_price, entry_time,
			leverage, margin, stop, target, last_mark, last_mark_at, granularity)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $6, $12) RETURNING id`,
			instrument, in.Side, notional, notional/in.Price, entry, db.TS(at), in.Leverage, margin, in.Stop, in.Target,
			in.Price, in.Granularity).Scan(&id); err != nil {
			return nil, err
		}
		return &id, journal(ctx, tx, at, "open", &id, "", key, map[string]any{
			"price": in.Price, "entry": entry, "spread": in.Spread, "margin": margin, "commission": in.Commission,
			"requestedNotional": in.Notional})
	})
	if err != nil {
		return 0, err
	}
	if id == nil {
		return 0, ErrRefused
	}
	return *id, nil
}

// sizeIn applies the caps of openPosition in scripts/portfolio.mjs to the ledger state inside the transaction
// of Open or Preview: the count of the open positions of the group, then the margin budget of the risk cap (riskPct of equity) and
// the allocation cap (allocationPct of equity minus the margin locked on the instrument). It returns the notional
// sized down to the budget, or a refusal. The instruments of oanda are one group and all others the second one, so the
// count of one never blocks the other. The third value names the limit that decides: positions, trade (the risk cap) or
// instrument (the allocation cap). A new rule here or in Open also needs a row in TestPreviewEqualsTheBooking.
func sizeIn(ctx context.Context, tx *sql.Tx, instrument string, in OpenInput) (float64, string, string, error) {
	equity, open, err := currentEquity(ctx, tx)
	if err != nil {
		return 0, "", "", err
	}
	group, locked := 0, 0.0
	for _, p := range open {
		if settings.NoSignals(p.instrument) == settings.NoSignals(instrument) {
			group++
		}
		if p.instrument == instrument {
			locked += p.margin
		}
	}
	if in.MaxPositions > 0 && group >= in.MaxPositions {
		return 0, fmt.Sprintf("max %d concurrent positions", in.MaxPositions), "positions", nil
	}
	riskCap, allocCap := math.Inf(1), math.Inf(1)
	if in.RiskPct > 0 {
		riskCap = (in.RiskPct / 100) * equity
	}
	if in.AllocationPct > 0 {
		allocCap = (in.AllocationPct/100)*equity - locked
	}
	maxMargin := math.Min(riskCap, allocCap)
	bound, limit := "allocation", "instrument"
	if riskCap <= allocCap {
		bound, limit = "risk", "trade"
	}
	if maxMargin <= 1e-9 {
		return 0, fmt.Sprintf("no budget (%s cap exhausted)", bound), limit, nil
	}
	return math.Min(in.Notional, maxMargin*in.Leverage), "", limit, nil
}

// Skip journals a refused decision once per key and books nothing.
func Skip(ctx context.Context, d *sql.DB, key, reason string, at time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return invalid("skip needs a reason")
	}
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "skip", key, nil, func(tx *sql.Tx, _ bool) (*int64, error) {
		return nil, journal(ctx, tx, at, "skip", nil, reason, key, nil)
	})
	return err
}

// Close closes a position at price. A second close of the same position fails with ErrClosed.
func Close(ctx context.Context, d *sql.DB, key string, positionID int64, price float64, reason string, at time.Time) error {
	if !positive(price) || strings.TrimSpace(reason) == "" {
		return invalid("close needs a price > 0 and a reason")
	}
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "close", key, &positionID, func(tx *sql.Tx, _ bool) (*int64, error) {
		p, err := load(ctx, tx, positionID)
		if err != nil {
			return nil, err
		}
		return &p.id, closeIn(ctx, tx, key, p, price, reason, at)
	})
	return err
}

// ClosePartial closes units of a position. The closed part becomes a child position
// (parent_id set) with proportional notional and margin, so each trade maps to one position.
func ClosePartial(ctx context.Context, d *sql.DB, key string, positionID int64, units, price float64, reason string, at time.Time) (int64, error) {
	if !positive(price) || strings.TrimSpace(reason) == "" {
		return 0, invalid("close needs a price > 0 and a reason")
	}
	if at.IsZero() {
		return 0, errNoTime
	}
	id, err := run(ctx, d, "close_partial", key, &positionID, func(tx *sql.Tx, _ bool) (*int64, error) {
		p, err := load(ctx, tx, positionID)
		if err != nil {
			return nil, err
		}
		if p.closed {
			return nil, ErrClosed
		}
		if !(units > 0 && units < p.units) {
			return nil, invalid("partial units must be > 0 and below the position units")
		}
		frac := units / p.units
		child := p
		child.notional, child.units, child.margin = p.notional*frac, units, p.margin*frac
		if err := tx.QueryRowContext(ctx, `INSERT INTO ledger_positions (instrument, side, notional, units, entry_price, entry_time,
			leverage, margin, stop, target, last_mark, last_mark_at, granularity, parent_id)
			SELECT instrument, side, CAST($2 AS DOUBLE PRECISION), CAST($3 AS DOUBLE PRECISION), entry_price, entry_time, leverage,
			CAST($4 AS DOUBLE PRECISION), stop, target, last_mark, last_mark_at, granularity, id
			FROM ledger_positions WHERE id = $1 RETURNING id`, p.id, child.notional, child.units, child.margin).Scan(&child.id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ledger_positions SET units = units - $2, notional = notional - $3, margin = margin - $4 WHERE id = $1`,
			p.id, child.units, child.notional, child.margin); err != nil {
			return nil, err
		}
		return &child.id, closeIn(ctx, tx, key, child, price, reason, at)
	})
	if err != nil {
		return 0, err
	}
	return *id, nil
}

// Fill closes the position when the bar reaches its stop or target, at the price fill.Check returns.
func Fill(ctx context.Context, d *sql.DB, key string, positionID int64, bar Bar) (bool, error) {
	if err := CheckBar(bar); err != nil {
		return false, err
	}
	id, err := run(ctx, d, "fill", key, &positionID, func(tx *sql.Tx, _ bool) (*int64, error) {
		p, err := load(ctx, tx, positionID)
		if err != nil {
			return nil, err
		}
		if p.closed {
			return nil, ErrClosed
		}
		price, reason := fill.Check(p.side == "long", p.stop, p.target, bar.Open, bar.High, bar.Low)
		if reason == "" {
			return nil, nil
		}
		return &p.id, closeIn(ctx, tx, key, p, price, reason, bar.Time)
	})
	return id != nil, err
}

// CheckBar refuses a bar that fill.Check cannot judge.
func CheckBar(bar Bar) error {
	if !positive(bar.Open) || !positive(bar.High) || !positive(bar.Low) || !(bar.Low <= bar.Open && bar.Open <= bar.High) || bar.Time.IsZero() {
		return invalid("bar needs open, high and low > 0, low <= open <= high and a time")
	}
	return nil
}

// Replay judges, oldest first, every stored candle of the position's instrument and granularity after its
// last judged bar, up to and including through. The caller sets through to the newest completed bar time,
// so a forming bar is never judged, and only once every bar up to through is stored: a bar stored later behind
// the last judged bar is never judged. The caller also replays through the newest completed bar before any
// ClosePartial on the position, so a replayed close is never dated before a booked partial close. Before the
// first replay, judging starts at the bar that contains the entry time, the next bar to complete after the
// entry (docs/fill-spec.md, entry bar). A bar that opened before the entry is judged with the entry price
// as its open: Open keeps the stop and target strictly beyond the entry after spread, so the gap rules cannot
// fire on it, and a fill on it is dated at the entry time. A bar that opens exactly at the entry time is
// judged with its own stored open, so a gap fill can fire on it. The first
// bar that reaches the stop or target closes the position at that bar's time and at the fill.Check price.
// The newest judged bar time is stored in the same transaction, so after a restart no bar is skipped or
// judged twice. A judged candle that fails the bar checks refuses the replay and writes nothing; bars after
// the fill bar are not judged. A repeated key returns its stored result, so the key must name both the
// position and through.
func Replay(ctx context.Context, d *sql.DB, key string, positionID int64, through time.Time) (bool, error) {
	if through.IsZero() {
		return false, errNoTime
	}
	id, err := run(ctx, d, "replay", key, &positionID, func(tx *sql.Tx, _ bool) (*int64, error) {
		p, err := load(ctx, tx, positionID)
		if err != nil {
			return nil, err
		}
		if p.closed {
			return nil, ErrClosed
		}
		if p.granularity == nil {
			return nil, invalid(fmt.Sprintf("position %d has no granularity to replay", p.id))
		}
		length, err := domain.GranularityDuration(*p.granularity)
		if err != nil {
			return nil, invalid(err.Error())
		}
		// A bar starting after entry_time - length still runs at the entry time, so it contains the entry.
		bars, err := judgeBars(ctx, tx, p.id, db.TS(through), db.TS(p.entryTime.Add(-length)))
		if err != nil || len(bars) == 0 {
			return nil, err
		}
		var closed *int64
		judged := bars[len(bars)-1].Time
		for _, bar := range bars {
			if err := CheckBar(bar); err != nil {
				return nil, fmt.Errorf("candle at %s: %w", bar.Time.Format(time.RFC3339), err)
			}
			open, at := bar.Open, bar.Time
			if bar.Time.Before(p.entryTime) {
				open, at = p.entry, p.entryTime
			}
			if price, reason := fill.Check(p.side == "long", p.stop, p.target, open, bar.High, bar.Low); reason != "" {
				if err := closeIn(ctx, tx, key, p, price, reason, at); err != nil {
					return nil, err
				}
				closed, judged = &p.id, bar.Time
				break
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE ledger_positions SET last_judged_at = $2 WHERE id = $1`, p.id, db.TS(judged))
		return closed, err
	})
	return id != nil, err
}

// judgeBars reads the stored candles of the position after its last judged bar up to through, oldest first.
// Before the first replay, it reads from the bar after firstAfter.
func judgeBars(ctx context.Context, tx *sql.Tx, id int64, through, firstAfter string) ([]Bar, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.time, c.open, c.high, c.low FROM candles c JOIN ledger_positions p
		ON c.instrument = p.instrument AND c.granularity = p.granularity
		WHERE p.id = $1 AND c.time <= $2
		AND (c.time > p.last_judged_at OR (p.last_judged_at IS NULL AND c.time > $3))
		ORDER BY c.time`, id, through, firstAfter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bars []Bar
	for rows.Next() {
		var b Bar
		if err := rows.Scan(&b.Time, &b.Open, &b.High, &b.Low); err != nil {
			return nil, err
		}
		bars = append(bars, b)
	}
	return bars, rows.Err()
}

// Mark sets the last mark of each open position whose instrument has a quote > 0. A position whose
// loss reaches its margin closes with reason "margin". Equity <= 0 halts the account. Stops and targets
// are judged by Fill and Replay.
func Mark(ctx context.Context, d *sql.DB, key string, quotes map[string]float64, at time.Time) error {
	return mark(ctx, d, key, quotes, nil, 0, 0, at)
}

// MarkCombo updates this combo after replay and returns the account halt at that bar, even on retry. The same
// transaction queues one halt message for a drawdown stop and one for a stop at equity <= 0. It also pauses the
// bot of the combo when its closed trades lost more than limit / maxPositions percent of the starting balance
// (checkPause).
func MarkCombo(ctx context.Context, d *sql.DB, key, instrument, granularity string, price, limit float64, maxPositions int, bar, at time.Time) (bool, error) {
	if !positive(price) || instrument == "" || granularity == "" || bar.IsZero() {
		return false, invalid("mark needs a combo, bar and positive price")
	}
	if !positive(limit) {
		limit = 20 // scripts/bot.mjs BOT_LOOP_DEFAULTS
	}
	event := alert.Event{Kind: "halt", Instrument: instrument, Timeframe: granularity, BarTime: bar.UTC()}
	if err := mark(ctx, d, key, map[string]float64{instrument: price}, &event, limit, maxPositions, at); err != nil {
		return false, err
	}
	var halted bool
	err := d.QueryRowContext(ctx, "SELECT mark_halted FROM ledger_requests WHERE idempotency_key=?", key).Scan(&halted)
	return halted, err
}

func mark(ctx context.Context, d *sql.DB, key string, quotes map[string]float64, event *alert.Event, limit float64, maxPositions int, at time.Time) error {
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "mark", key, nil, func(tx *sql.Tx, halted bool) (*int64, error) {
		lang := languageIn(ctx, tx)
		if event != nil {
			event.Language = lang
		}
		open, err := openPositions(ctx, tx)
		if err != nil {
			return nil, err
		}
		remaining := len(open)
		for _, p := range open {
			q, ok := quotes[p.instrument]
			if !ok || !positive(q) || event != nil && (p.granularity == nil || *p.granularity != event.Timeframe) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE ledger_positions SET last_mark = $2, last_mark_at = $3 WHERE id = $1`, p.id, q, db.TS(at)); err != nil {
				return nil, err
			}
			if unrealized(p.side, p.entry, p.units, q) <= -p.margin {
				if err := closeIn(ctx, tx, key, p, q, "margin", at); err != nil {
					return nil, err
				}
				remaining--
			}
		}
		equity, _, err := currentEquity(ctx, tx)
		if err != nil {
			return nil, err
		}
		if equity <= 0 && (!halted || remaining > 0) {
			err = haltIn(ctx, tx, key, "equity <= 0", at)
			if err == nil && event != nil {
				e := *event
				e.Message = say.Format(lang, "bot halted — equity %.2f, all positions closed", equity)
				e.DeepLink = consoleLink(ctx, tx, "/portfolio")
				err = alert.Enqueue(ctx, tx, e)
			}
		} else {
			err = journal(ctx, tx, at, "mark", nil, "", key, map[string]any{"equity": equity})
			if err == nil && event != nil {
				err = checkDrawdown(ctx, tx, key, at, *event, halted, equity, limit)
			}
		}
		if err == nil && event != nil {
			err = checkPause(ctx, tx, key, at, *event, limit, maxPositions)
		}
		if err == nil && event != nil {
			_, err = tx.ExecContext(ctx, `UPDATE ledger_requests SET mark_halted=(SELECT halted FROM ledger_account WHERE id=1)
				WHERE idempotency_key=?`, key)
		}
		return nil, err
	})
	return err
}

func checkDrawdown(ctx context.Context, tx *sql.Tx, key string, at time.Time, event alert.Event, halted bool, equity, limit float64) error {
	var peak float64
	if err := tx.QueryRowContext(ctx, `UPDATE ledger_account SET peak_equity=max(coalesce(peak_equity,0),?)
		WHERE id=1 RETURNING peak_equity`, equity).Scan(&peak); err != nil {
		return err
	}
	if halted || peak <= 0 {
		return nil
	}
	pct := (peak - equity) / peak * 100
	if pct <= limit {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ledger_account SET halted=true WHERE id=1"); err != nil {
		return err
	}
	reason := fmt.Sprintf("kill-switch: drawdown %.1f%% > %g%%", pct, limit)
	if err := journal(ctx, tx, at, "halt", nil, reason, key, map[string]any{"peak": peak, "equity": equity}); err != nil {
		return err
	}
	event.Message = say.Format(event.Language, "bot halted — drawdown %.1f%% (equity %.2f)", pct, equity)
	event.DeepLink = consoleLink(ctx, tx, "/portfolio")
	return alert.Enqueue(ctx, tx, event)
}

// Halt is the kill switch: it closes every open position at its last mark and halts the account.
func Halt(ctx context.Context, d *sql.DB, key, reason string, at time.Time) error {
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "halt", key, nil, func(tx *sql.Tx, _ bool) (*int64, error) {
		return nil, haltIn(ctx, tx, key, reason, at)
	})
	return err
}

// ResetHalt clears a halt and re-baselines the peak only on that transition.
func ResetHalt(ctx context.Context, d *sql.DB, key string, at time.Time) error {
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "reset", key, nil, func(tx *sql.Tx, halted bool) (*int64, error) {
		if !halted {
			return nil, nil
		}
		equity, _, err := currentEquity(ctx, tx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ledger_account SET halted = false, peak_equity = ? WHERE id = 1`, equity); err != nil {
			return nil, err
		}
		return nil, journal(ctx, tx, at, "reset", nil, "", key, nil)
	})
	return err
}

// ResetBalance starts the account afresh: it closes every open position, sets cash and peak equity to the starting
// balance and clears a halt. A position closes at the newest stored bar close of its combo, else at its last mark.
// The journal row keeps the account values from before the reset and the highest trade ID, which BalanceReset reads.
func ResetBalance(ctx context.Context, d *sql.DB, key string, at time.Time) error {
	if at.IsZero() {
		return errNoTime
	}
	_, err := run(ctx, d, "reset_balance", key, nil, func(tx *sql.Tx, halted bool) (*int64, error) {
		var cash float64
		var peak *float64
		if err := tx.QueryRowContext(ctx, `SELECT cash, peak_equity FROM ledger_account WHERE id = 1`).Scan(&cash, &peak); err != nil {
			return nil, err
		}
		open, err := openPositions(ctx, tx)
		if err != nil {
			return nil, err
		}
		for _, p := range open {
			var price float64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT close FROM candles WHERE instrument = $1 AND granularity = $2
				ORDER BY time DESC LIMIT 1), $3)`, p.instrument, p.granularity, p.lastMark).Scan(&price); err != nil {
				return nil, err
			}
			if err := closeIn(ctx, tx, key, p, price, "reset", at); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ledger_account SET cash = starting_balance, peak_equity = starting_balance, halted = false WHERE id = 1`); err != nil {
			return nil, err
		}
		var through int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM ledger_trades`).Scan(&through); err != nil {
			return nil, err
		}
		return nil, journal(ctx, tx, at, "reset", nil, "balance", key, map[string]any{
			"cash": cash, "peakEquity": peak, "halted": halted, "throughTradeId": through})
	})
	return err
}

// BalanceReset returns the time of the newest balance reset and its last trade ID. Trades with a higher ID count from
// the reset. Without a reset the time is nil and the ID is 0.
func BalanceReset(ctx context.Context, tx *sql.Tx) (*time.Time, int64, error) {
	var at time.Time
	var through int64
	err := tx.QueryRowContext(ctx, `SELECT at, context->>'throughTradeId' FROM ledger_journal
		WHERE action = 'reset' AND reason = 'balance' ORDER BY id DESC LIMIT 1`).Scan(&at, &through)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return &at, through, nil
}

func haltIn(ctx context.Context, tx *sql.Tx, key, reason string, at time.Time) error {
	open, err := openPositions(ctx, tx)
	if err != nil {
		return err
	}
	for _, p := range open {
		if err := closeIn(ctx, tx, key, p, p.lastMark, "halt", at); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ledger_account SET halted = true WHERE id = 1`); err != nil {
		return err
	}
	return journal(ctx, tx, at, "halt", nil, reason, key, nil)
}

// closeIn inserts the trade first; the UNIQUE key on ledger_trades.position_id turns a second close into no row,
// which returns ErrClosed.
func closeIn(ctx context.Context, tx *sql.Tx, key string, p position, price float64, reason string, at time.Time) error {
	realized := unrealized(p.side, p.entry, p.units, price)
	res, err := tx.ExecContext(ctx, `INSERT INTO ledger_trades (position_id, instrument, side, notional, units, entry_price, entry_time,
		close_price, close_time, leverage, realized, close_reason, granularity)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (position_id) DO NOTHING`,
		p.id, p.instrument, p.side, p.notional, p.units, p.entry, db.TS(p.entryTime), price, db.TS(at), p.leverage, realized, reason, p.granularity)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrClosed
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ledger_account SET cash = cash + ($1 + $2) WHERE id = 1`, p.margin, realized); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ledger_positions SET closed_at = $2 WHERE id = $1`, p.id, db.TS(at)); err != nil {
		return err
	}
	return journal(ctx, tx, at, "close", &p.id, reason, key, map[string]any{"price": price, "realized": realized})
}

// currentEquity returns the equity and the open positions it was computed from.
func currentEquity(ctx context.Context, tx *sql.Tx) (float64, []position, error) {
	var cash float64
	if err := tx.QueryRowContext(ctx, "SELECT cash FROM ledger_account WHERE id=1").Scan(&cash); err != nil {
		return 0, nil, err
	}
	open, err := openPositions(ctx, tx)
	if err != nil {
		return 0, nil, err
	}
	return portfolioEquity(cash, open), open, nil
}

// Match Node's separate sums in position ID order. Regrouping can turn equality into a breach.
func portfolioEquity(cash float64, open []position) float64 {
	var margin, pnl float64
	for _, p := range open {
		margin += p.margin
		pnl += unrealized(p.side, p.entry, p.units, p.lastMark)
	}
	return cash + margin + pnl
}

const positionCols = `id, instrument, side, notional, units, entry_price, leverage, margin, stop, last_mark, target, entry_time, granularity, closed_at IS NOT NULL`

func scanPosition(row interface{ Scan(...any) error }) (position, error) {
	var p position
	err := row.Scan(&p.id, &p.instrument, &p.side, &p.notional, &p.units, &p.entry, &p.leverage, &p.margin, &p.stop,
		&p.lastMark, &p.target, &p.entryTime, &p.granularity, &p.closed)
	return p, err
}

func load(ctx context.Context, tx *sql.Tx, id int64) (position, error) {
	p, err := scanPosition(tx.QueryRowContext(ctx, `SELECT `+positionCols+` FROM ledger_positions WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, invalid(fmt.Sprintf("unknown position %d", id))
	}
	return p, err
}

func openPositions(ctx context.Context, tx *sql.Tx) ([]position, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+positionCols+` FROM ledger_positions WHERE closed_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []position
	for rows.Next() {
		p, err := scanPosition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PaperPortfolio reads one account and its open positions together. An unseeded ledger has no view.
func PaperPortfolio(ctx context.Context, d *sql.DB) (map[string]any, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return paperPortfolio(ctx, tx)
}

func paperPortfolio(ctx context.Context, tx *sql.Tx) (map[string]any, error) {
	var cash float64
	var halted bool
	err := tx.QueryRowContext(ctx, "SELECT cash, halted FROM ledger_account WHERE id=1").Scan(&cash, &halted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	open, err := openPositions(ctx, tx)
	if err != nil {
		return nil, err
	}
	positions := make([]map[string]any, 0, len(open))
	for _, p := range open {
		profit := unrealized(p.side, p.entry, p.units, p.lastMark)
		positions = append(positions, map[string]any{
			"id": p.id, "instrument": p.instrument, "side": p.side, "notional": p.notional, "units": p.units,
			"entry_price": p.entry, "entry_time": p.entryTime, "leverage": p.leverage, "margin": p.margin,
			"stop": p.stop, "target": p.target, "last_mark": p.lastMark, "granularity": p.granularity, "unrealized": profit,
		})
	}
	return map[string]any{"cash": cash, "halted": halted, "equity": portfolioEquity(cash, open), "positions": positions}, nil
}

type DecisionOutcome string

const (
	DecisionSuccessful DecisionOutcome = "successful"
	DecisionFailed     DecisionOutcome = "failed"
)

// DecisionDetail builds the canonical journal context for a recorded decision.
func DecisionDetail(snapshotID int64, proposal domain.Decision, blocked *domain.Decision, outcome DecisionOutcome) (map[string]any, error) {
	if outcome != DecisionSuccessful && !(outcome == DecisionFailed && proposal.Action == "hold") {
		return nil, invalid("invalid paper decision outcome")
	}
	detail := map[string]any{"snapshotId": snapshotID, "proposal": proposal, "outcome": outcome}
	if blocked != nil {
		if outcome != DecisionSuccessful || proposal.Action != "hold" || proposal.Reasoning == "" || blocked.Action != "open" || blocked.CheckShape() != nil {
			return nil, invalid("invalid blocked paper open")
		}
		detail["blockedOpen"] = blocked
	}
	return detail, nil
}

// JournalDecision joins the queue's write transaction without booking a trade.
// Only a new snapshot may create a journal entry. Replays verify the original.
func JournalDecision(ctx context.Context, tx *sql.Tx, key string, snapshotID int64, proposal domain.Decision, blocked *domain.Decision, outcome DecisionOutcome, newSnapshot bool) error {
	detail, err := DecisionDetail(snapshotID, proposal, blocked, outcome)
	if err != nil {
		return err
	}
	if newSnapshot {
		return journal(ctx, tx, time.Now(), "decision", nil, proposal.Reasoning, key, detail)
	}
	want, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	// Legacy entries lack the outcome. Still require the exact original proposal and link.
	delete(detail, "outcome")
	legacy, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	var matches int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ledger_journal
		WHERE action='decision' AND idempotency_key=$1 AND context IN ($2,$4) AND COALESCE(reason,'')=$3`,
		key, string(want), proposal.Reasoning, string(legacy)).Scan(&matches); err != nil {
		return err
	}
	if matches != 1 {
		return invalid("snapshot has no matching decision journal entry")
	}
	return nil
}

// journal binds detail as JSON text, or NULL when it is nil.
func journal(ctx context.Context, tx *sql.Tx, at time.Time, action string, positionID *int64, reason, key string, detail map[string]any) error {
	var ctxJSON *string
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		s := string(b)
		ctxJSON = &s
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO ledger_journal (at, action, position_id, reason, context, idempotency_key)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, NULLIF($6, ''))`, db.TS(at), action, positionID, reason, ctxJSON, key)
	return err
}
