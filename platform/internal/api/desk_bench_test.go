package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// seedDeskAtLiveSize fills the desk tables at about the size of the live store: 20 instruments, 3 granularities,
// 10,000 signals, 1,000 candles per instrument and granularity, and 10 imported and 100 ledger trades per instrument.
func seedDeskAtLiveSize(tb testing.TB, db *sql.DB) {
	tb.Helper()
	const instruments, signals, candles, trades = 20, 10000, 1000, 10
	grans := []string{"H1", "M15", "M5"}
	step := map[string]time.Duration{"H1": time.Hour, "M15": 15 * time.Minute, "M5": 5 * time.Minute}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(t time.Time) string { return t.Format("2006-01-02T15:04:05.000000Z") }
	sym := func(i int) string { return fmt.Sprintf("I%02d/USD", i) }
	var rows []string
	insert := func(table string) {
		for len(rows) > 0 {
			n := min(len(rows), 500)
			if _, err := db.ExecContext(context.Background(), "INSERT INTO "+table+" VALUES "+strings.Join(rows[:n], ",")); err != nil {
				tb.Fatal(err)
			}
			rows = rows[n:]
		}
	}
	for i := range instruments {
		rows = append(rows, fmt.Sprintf("('%s','Instrument %d','m%d','%s')", sym(i), i, i%4, ts(base)))
	}
	insert("instruments (symbol,name,market,created_at)")
	for i := range instruments {
		for _, g := range grans {
			for k := range candles {
				rows = append(rows, fmt.Sprintf("('%s','%s','%s',1,2,0.5,1.5,10)", sym(i), g, ts(base.Add(time.Duration(k)*step[g]))))
			}
		}
	}
	insert("candles")
	for n := range signals {
		g := grans[(n/instruments)%len(grans)]
		at := base.Add(time.Duration(n/(instruments*len(grans))) * step[g])
		rows = append(rows, fmt.Sprintf("('%s','%s','%s','supertrend-flip','%s')", sym(n%instruments), g, ts(at), []string{"buy", "sell"}[n%2]))
	}
	insert("signals (instrument,granularity,time,kind,signal)")
	for i := range instruments {
		for k := range trades {
			at := base.Add(time.Duration(k) * time.Hour)
			rows = append(rows, fmt.Sprintf("('t%d-%d',%d,'%s','long',100,1,1,'%s',2,'%s',20,%d,'target')",
				i, k, i*trades+k, sym(i), ts(at), ts(at.Add(time.Hour)), k%3-1))
		}
	}
	insert("trades (source_key,position_id,instrument,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason)")
	const ledgerTrades = 100
	for id := range instruments * ledgerTrades {
		at := ts(base.Add(time.Duration(id) * time.Minute))
		rows = append(rows, fmt.Sprintf("(%d,'%s','long',100,1,1,'%s',20,5,0.5,1,'%s','%s')", id+1, sym(id%instruments), at, at, at))
	}
	insert("ledger_positions (id,instrument,side,notional,units,entry_price,entry_time,leverage,margin,stop,last_mark,last_mark_at,closed_at)")
	if _, err := db.ExecContext(context.Background(), `INSERT INTO ledger_trades (position_id,instrument,side,notional,units,entry_price,entry_time,
		close_price,close_time,leverage,realized,close_reason) SELECT id,instrument,side,notional,units,entry_price,entry_time,2,closed_at,leverage,id%3-1,'target' FROM ledger_positions`); err != nil {
		tb.Fatal(err)
	}
}

// BenchmarkDeskQuery times the desk query on SQLite with the live-size seed.
func BenchmarkDeskQuery(b *testing.B) {
	db := testutil.DB(b)
	seedDeskAtLiveSize(b, db)
	ctx := context.Background()
	var n int
	for b.Loop() {
		rows, err := db.QueryContext(ctx, deskQuery)
		if err != nil {
			b.Fatal(err)
		}
		n = 0
		for rows.Next() {
			var symbol, name, market string
			var gran, lastSignal *string
			var last, lastSignalAt *time.Time
			var signals, trades, wins int
			var realized float64
			if err := rows.Scan(&symbol, &name, &market, &gran, &last, &signals, &lastSignal, &lastSignalAt, &trades, &wins, &realized); err != nil {
				b.Fatal(err)
			}
			n++
		}
		if err := rows.Err(); err != nil {
			b.Fatal(err)
		}
		rows.Close()
	}
	if n != 60 {
		b.Fatalf("one row per instrument and granularity, got %d", n)
	}
}
