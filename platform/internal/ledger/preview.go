package ledger

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

// TradePreview is the largest next trade on the account at At. Refusal is halted, positions, trade, instrument or cash. With
// cash, only Size, Locked, Limit and LimitPct stay set, and with every other refusal no other pointer is set.
type TradePreview struct {
	At                 time.Time    `json:"at"`
	Equity             float64      `json:"equity"`
	FreeCash           float64      `json:"freeCash"`
	OpenPositions      int          `json:"openPositions"` // of the group that MaxPositions counts
	MaxPositions       int          `json:"maxPositions"`
	Size               *float64     `json:"size"`
	Locked             *float64     `json:"locked"`
	Leverage           float64      `json:"leverage"`
	Limit              *string      `json:"limit"` // trade for RiskPct, instrument for AllocationPct
	LimitPct           *float64     `json:"limitPct"`
	LockedOnInstrument float64      `json:"lockedOnInstrument"`
	LossPerPercent     *float64     `json:"lossPerPercent"` // 1% of Size, without costs
	Refusal            *string      `json:"refusal"`
	Plan               *PlanPreview `json:"plan"`
}

// PlanPreview is the estimate for a close exactly at the stop. A price that jumps over the stop loses more.
type PlanPreview struct {
	Spread             float64 `json:"spread"`
	Loss               float64 `json:"loss"`
	LossPct            float64 `json:"lossPct"` // of the equity
	CanCloseBeforeStop bool    `json:"canCloseBeforeStop"`
}

// Preview calculates what Open would book for in with a wish above every limit. It ignores Notional and WatchedPair. Without
// a Side there is no plan, and the answer has no loss. Its one transaction only reads: the SQLite driver starts a read-only
// transaction with a plain BEGIN in place of the BEGIN IMMEDIATE of a write, and in WAL mode such a reader sees one snapshot,
// never takes the write lock and never waits for it.
func Preview(ctx context.Context, d *sql.DB, in OpenInput, at time.Time) (TradePreview, error) {
	in.Notional = math.MaxFloat64
	if in.Side != "" {
		if err := in.Validate(at); err != nil {
			return TradePreview{}, err
		}
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TradePreview{}, err
	}
	defer tx.Rollback()
	out := TradePreview{At: at.UTC(), MaxPositions: in.MaxPositions, Leverage: in.Leverage}
	var halted bool
	err = tx.QueryRowContext(ctx, `SELECT cash, halted FROM ledger_account WHERE id = 1`).Scan(&out.FreeCash, &halted)
	if errors.Is(err, sql.ErrNoRows) {
		return TradePreview{}, ErrNoAccount
	} else if err != nil {
		return TradePreview{}, err
	}
	open, err := openPositions(ctx, tx)
	if err != nil {
		return TradePreview{}, err
	}
	out.Equity = portfolioEquity(out.FreeCash, open)
	instrument := strings.TrimSpace(in.Instrument)
	for _, p := range open {
		if settings.NoSignals(p.instrument) == settings.NoSignals(instrument) {
			out.OpenPositions++
		}
		if p.instrument == instrument {
			out.LockedOnInstrument += p.margin
		}
	}
	if halted {
		out.Refusal = new("halted")
		return out, nil
	}
	size, refusal, limit, err := sizeIn(ctx, tx, instrument, in)
	if err != nil {
		return TradePreview{}, err
	}
	if refusal != "" {
		out.Refusal = &limit
		return out, nil
	}
	locked, pct := size/in.Leverage, in.RiskPct
	if limit == "instrument" {
		pct = in.AllocationPct
	}
	out.Size, out.Locked, out.Limit, out.LimitPct = &size, &locked, &limit, &pct
	if out.FreeCash < locked+in.Commission {
		out.Refusal = new("cash")
		return out, nil
	}
	out.LossPerPercent = new(size / 100)
	if in.Side != "" {
		result := unrealized(in.Side, EntryPrice(in.Side, in.Price, in.Spread), size/in.Price, in.Stop)
		loss := in.Commission - result
		// The margin rule of the ledger leaves the commission out.
		out.Plan = &PlanPreview{Spread: in.Spread, Loss: loss, LossPct: loss / out.Equity * 100, CanCloseBeforeStop: result <= -locked}
	}
	return out, nil
}
