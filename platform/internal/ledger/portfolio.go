package ledger

import (
	"context"
	"database/sql"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// ConsolePortfolio adds the console's totals and recent closes to the same
// read snapshot without changing the model's frozen PaperPortfolio input. The
// totals count from the newest balance reset; older trades carry beforeReset.
func ConsolePortfolio(ctx context.Context, d *sql.DB, now time.Time) (map[string]any, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	view, err := paperPortfolio(ctx, tx)
	if err != nil || view == nil {
		return view, err
	}
	var start, realized, today, margin, pnl float64
	for _, p := range view["positions"].([]map[string]any) {
		margin += p["margin"].(float64)
		pnl += p["unrealized"].(float64)
	}
	resetAt, through, err := BalanceReset(ctx, tx)
	if err != nil {
		return nil, err
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	err = tx.QueryRowContext(ctx, `SELECT (SELECT starting_balance FROM ledger_account WHERE id=1),
		COALESCE(sum(realized),0), COALESCE(sum(realized) FILTER (WHERE close_time>=? AND close_time<?),0)
		FROM ledger_trades WHERE id>?`, db.TS(midnight), db.TS(midnight.AddDate(0, 0, 1)), through).Scan(&start, &realized, &today)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, position_id, instrument, side, notional, entry_price, entry_time,
		close_price, close_time, leverage, realized, close_reason, granularity FROM ledger_trades ORDER BY id DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	trades := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		trade := make(map[string]any, len(columns))
		for i, name := range columns {
			trade[name] = values[i]
		}
		if trade["id"].(int64) <= through {
			trade["beforeReset"] = true
		}
		trades = append(trades, trade)
	}
	view["startingBalance"], view["marginLocked"], view["unrealized"], view["resetAt"] = start, margin, pnl, resetAt
	view["trades"], view["realizedTotal"], view["dayPnl"] = trades, realized, today+pnl
	return view, rows.Err()
}
