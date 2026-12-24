package ledger

import (
	"context"
	"database/sql"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// openReason joins the decision that opened position p as od. The bot journals its open as "<decision key>:open".
// A partial close books a child position, while the open row names its parent.
const openReason = `
	LEFT JOIN ledger_journal o ON o.action='open' AND o.position_id=COALESCE(p.parent_id,p.id) AND o.idempotency_key LIKE '%:open'
	LEFT JOIN ledger_journal od ON od.action='decision' AND od.idempotency_key=substr(o.idempotency_key,1,length(o.idempotency_key)-length(':open'))`

// ConsolePortfolio adds the console's totals, the recent closes and the reasons of the decisions to the same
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
	var count, wins int64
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
		COALESCE(sum(realized),0), COALESCE(sum(realized) FILTER (WHERE close_time>=? AND close_time<?),0),
		count(*), count(*) FILTER (WHERE realized>0)
		FROM ledger_trades WHERE id>?`, db.TS(midnight), db.TS(midnight.AddDate(0, 0, 1)), through).Scan(&start, &realized, &today, &count, &wins)
	if err != nil {
		return nil, err
	}
	if err := addOpenReasons(ctx, tx, view["positions"].([]map[string]any)); err != nil {
		return nil, err
	}
	// The bot journals its close as "<decision key>:close".
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.position_id, t.instrument, t.side, t.notional, t.entry_price, t.entry_time,
		t.close_price, t.close_time, t.leverage, t.realized, t.close_reason, t.granularity, od.reason AS open_reason, cd.reason AS close_decision
		FROM ledger_trades t
		LEFT JOIN ledger_positions p ON p.id=t.position_id`+openReason+`
		LEFT JOIN ledger_journal c ON t.close_reason='decision' AND c.action='close' AND c.position_id=t.position_id AND c.idempotency_key LIKE '%:close'
		LEFT JOIN ledger_journal cd ON cd.action='decision' AND cd.idempotency_key=substr(c.idempotency_key,1,length(c.idempotency_key)-length(':close'))
		ORDER BY t.id DESC LIMIT 50`)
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
	view["tradeCount"], view["winCount"] = count, wins
	return view, rows.Err()
}

func addOpenReasons(ctx context.Context, tx *sql.Tx, positions []map[string]any) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.id, od.reason FROM ledger_positions p`+openReason+` WHERE p.closed_at IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	reasons := map[int64]*string{}
	for rows.Next() {
		var id int64
		var reason *string
		if err := rows.Scan(&id, &reason); err != nil {
			return err
		}
		reasons[id] = reason
	}
	for _, p := range positions {
		p["open_reason"] = reasons[p["id"].(int64)]
	}
	return rows.Err()
}
