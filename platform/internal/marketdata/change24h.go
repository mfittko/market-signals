package marketdata

import (
	"context"
	"database/sql"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

// Change24h is the Node engine's change24hPct for an instrument, whatever timeframe the chart shows. The series
// is M5 when stored, else the timeframe of the instrument's newest stored row. The base is that series' close
// nearest now minus 24 h, the earlier one at equal distance; the numerator is the forming bar's close when it
// has a price, else the series' newest close. It returns nil when no base qualifies: no rows, a base older
// than 26 h or a non-positive price. The caller then keeps its own value, as the engine does. A failed read
// also returns nil.
func Change24h(ctx context.Context, d *sql.DB, instrument string, tail *Candle, now time.Time) *float64 {
	gran := "M5"
	var one int
	if err := d.QueryRowContext(ctx, `SELECT 1 FROM candles WHERE instrument = $1 AND granularity = 'M5' LIMIT 1`, instrument).Scan(&one); err != nil {
		if err := d.QueryRowContext(ctx, `SELECT granularity FROM candles WHERE instrument = $1 ORDER BY time DESC LIMIT 1`, instrument).Scan(&gran); err != nil {
			return nil
		}
	}
	var last float64
	if tail != nil && tail.Close > 0 {
		last = tail.Close
	} else if err := d.QueryRowContext(ctx, `SELECT close FROM candles WHERE instrument = $1 AND granularity = $2 ORDER BY time DESC LIMIT 1`, instrument, gran).Scan(&last); err != nil {
		return nil
	}
	if !(last > 0) {
		return nil
	}
	target := now.Add(-24 * time.Hour)
	type bar struct {
		t     time.Time
		close float64
	}
	read := func(q string) *bar {
		var b bar
		if err := d.QueryRowContext(ctx, q, instrument, gran, db.TS(target)).Scan(&b.t, &b.close); err != nil {
			return nil
		}
		return &b
	}
	before := read(`SELECT time, close FROM candles WHERE instrument = $1 AND granularity = $2 AND time <= $3 ORDER BY time DESC LIMIT 1`)
	after := read(`SELECT time, close FROM candles WHERE instrument = $1 AND granularity = $2 AND time > $3 ORDER BY time ASC LIMIT 1`)
	base := before
	if before == nil || after != nil && after.t.Sub(target) < target.Sub(before.t) {
		base = after
	}
	if base == nil || !(base.close > 0) || now.Sub(base.t) > 26*time.Hour {
		return nil
	}
	v := indicator.ToFixed((last-base.close)/base.close*100, 2)
	return &v
}
