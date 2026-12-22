package evaluation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func hour(day, h int) time.Time { return start.AddDate(0, 0, day).Add(time.Duration(h) * time.Hour) }

// hourly stores the H1 bars of the days from first up to last with the prices of f.
func hourly(t *testing.T, d *sql.DB, instrument string, first, last int, f func(i int) (open, high, low, close float64)) {
	t.Helper()
	for i := first * 24; i < last*24; i++ {
		o, h, l, c := f(i)
		exec(t, d, "INSERT INTO candles VALUES(?,'H1',?,?,?,?,?,0)", instrument, db.TS(hour(0, i)), o, h, l, c)
	}
}

func flat(price float64) func(int) (float64, float64, float64, float64) {
	return func(int) (float64, float64, float64, float64) { return price, price, price, price }
}

func wave(i int) (float64, float64, float64, float64) {
	at := func(i int) float64 { return 100 + 8*math.Sin(float64(i)/7) + 3*math.Cos(float64(i)/3) }
	o, c := at(i), at(i+1)
	return o, max(o, c) + 1, min(o, c) - 1, c
}

type paperTrade struct {
	ledger.OpenInput
	key      string // names the trade; the open key follows from it
	version  int    // 0 opens the position without a strategy
	at, till time.Time
	exit     float64
	reason   string
}

// book opens and closes one position as the bot journals it.
func book(t *testing.T, d *sql.DB, p paperTrade) {
	t.Helper()
	open := p.key
	if p.version > 0 {
		open += ":open"
		exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,?,?,'bar','engine',?,'test')`,
			p.key, p.Instrument, *p.Granularity, fmt.Sprintf(`{"engineStrategy":{"name":"A","dbVersion":%d,"version":"abcd1234"}}`, p.version))
	}
	id, err := ledger.Open(t.Context(), d, open, p.OpenInput, p.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(t.Context(), d, p.key+":close", id, p.exit, p.reason, p.till); err != nil {
		t.Fatal(err)
	}
}

// day books a long of version at 10:00 that closes two bars later with result r. On flat bars at 100 its spread of 1
// and its risk of 10 give each twin an R of -0.1.
func day(t *testing.T, d *sql.DB, version, n int, r float64) {
	t.Helper()
	book(t, d, paperTrade{key: fmt.Sprintf("v%d-%d", version, n), version: version, at: hour(n, 10), till: hour(n, 12), exit: 101 + 10*r, reason: "decision",
		OpenInput: ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Spread: 1, Leverage: 10, Stop: 91, Granularity: new("H1")}})
}

// alternate gives an even day mid+0.5 and an odd day mid-0.5. Over 20 such days a block of 5 days sums to 5*mid+0.5 or
// 5*mid-0.5, each with probability 1/2. A round has four blocks, so its mean goes from mid-0.1 to mid+0.1 and reaches
// each end with probability 1/16. That is above the 2.5% tails, so the interval is exactly this range.
func alternate(n int, mid float64) float64 { return mid + 0.5 - float64(n%2) }

func scoreboard(t *testing.T, d *sql.DB) []ScoreRow {
	t.Helper()
	board := report(t, d, 0).Scoreboard
	for i := range board {
		board[i].trades = nil
	}
	return board
}

func checkRange(t *testing.T, name string, got *[2]float64, lo, hi float64) {
	t.Helper()
	if got == nil || !near(&got[0], lo) || !near(&got[1], hi) {
		t.Errorf("%s: %v, want %v to %v", name, got, lo, hi)
	}
}

func TestTwinsMatchTheirTrade(t *testing.T) {
	d := seeded(t)
	// The price of a bar names its instrument and its time.
	hourly(t, d, "X", 0, 4, func(i int) (float64, float64, float64, float64) { return flat(100 + float64(i)/100)(i) })
	hourly(t, d, "OTHER", 0, 4, func(i int) (float64, float64, float64, float64) { return flat(1000 + float64(i))(i) })
	for i := range 4 * 24 * 12 {
		exec(t, d, "INSERT INTO candles VALUES('X','M5',?1,?2,?2,?2,?2,0)", db.TS(bar(i)), 500+float64(i)/100)
	}
	gran := map[string]time.Duration{"H1": time.Hour, "M5": 5 * time.Minute}
	price := func(tr trade, closes time.Time) float64 {
		i := float64(closes.Sub(start)/gran[*tr.granularity] - 1)
		if tr.instrument == "OTHER" {
			return 1000 + i
		}
		return map[string]float64{"H1": 100, "M5": 500}[*tr.granularity] + i/100
	}
	from, to := hour(1, 10), hour(3, 0)
	for _, p := range []paperTrade{
		{key: "long", at: from, till: hour(1, 12), OpenInput: ledger.OpenInput{Instrument: "X", Side: "long", Price: 101, Spread: 0.5, Stop: 97, Target: new(110.0), Granularity: new("H1")}},
		{key: "short", at: hour(2, 0), till: hour(2, 3), OpenInput: ledger.OpenInput{Instrument: "OTHER", Side: "short", Price: 1040, Spread: 2, Stop: 1055, Granularity: new("H1")}},
		{key: "five", at: hour(2, 15).Add(25 * time.Minute), till: to, OpenInput: ledger.OpenInput{Instrument: "X", Side: "short", Price: 505, Spread: 0.1, Stop: 506, Target: new(503.0), Granularity: new("M5")}},
	} {
		p.version, p.Notional, p.Leverage, p.exit, p.reason = 1, 100, 10, p.Price, "decision"
		book(t, d, p)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	board, err := readTrades(t.Context(), tx)
	if err != nil || len(board) != 1 || len(board[0].trades) != 3 {
		t.Fatalf("board: %+v %v", board, err)
	}
	for _, tr := range board[0].trades {
		m, err := loadMarket(t.Context(), tx, pair{tr.instrument, *tr.granularity}, gran[*tr.granularity], from)
		if err != nil {
			t.Fatal(err)
		}
		twins := m.twins(rand.New(rand.NewPCG(1, 1)), tr, from, to)
		if len(twins) != 100 {
			t.Fatalf("%s %s: %d twins", tr.instrument, tr.side, len(twins))
		}
		times := map[time.Time]bool{}
		for _, w := range twins {
			times[w.at] = true
			if w.at.Hour() != tr.entryTime.Hour() || w.at.Before(from) || w.at.After(to) {
				t.Errorf("%s %s: twin at %v", tr.instrument, tr.side, w.at)
			}
			spread := w.entry - price(tr, w.at)
			if tr.side == "short" {
				spread = -spread
			}
			if !near(&spread, *tr.spread) || !near(new(w.stop-w.entry), tr.stop-tr.entryPrice) || (w.target == nil) != (tr.target == nil) ||
				w.target != nil && !near(new(*w.target-w.entry), *tr.target-tr.entryPrice) {
				t.Errorf("trade %+v, twin %+v, spread %v", tr, w, spread)
			}
		}
		// Hour 10 closes on days 1 and 2, hour 0 on days 2 and 3, and hour 15 has twelve M5 closes on days 1 and 2.
		if *tr.granularity == "H1" && len(times) != 2 || *tr.granularity == "M5" && len(times) != 24 {
			t.Errorf("%s %s: entries at %v", tr.instrument, tr.side, times)
		}
	}
}

func TestTwinExits(t *testing.T) {
	entry := bar(1)
	long := trade{side: "long", closeReason: "stop", entryTime: entry, closeTime: entry, entryPrice: 101, stop: 91, target: new(111.0), spread: new(1.0)}
	short := long
	short.side, short.entryPrice, short.stop, short.target = "short", 99, 109, new(89.0)
	decision := func(tr trade, till time.Time) trade {
		tr.closeReason, tr.closeTime = "decision", till
		return tr
	}
	calm := [4]float64{100, 103, 98, 102}
	for _, tc := range []struct {
		name  string
		trade trade
		bars  [][4]float64 // open, high, low, close after the entry bar
		want  float64
	}{
		{"stop", long, [][4]float64{calm, {100, 101, 90, 95}, calm}, -1},
		{"target", long, [][4]float64{calm, {100, 112, 99, 110}, calm}, 1},
		{"gap through the stop", long, [][4]float64{{85, 86, 84, 85}, calm}, -1.6},
		{"short stop", short, [][4]float64{calm, {100, 110, 99, 100}, calm}, -1},
		{"short target", short, [][4]float64{calm, {100, 101, 88, 90}, calm}, 1},
		{"bar cap of a decision close", decision(long, bar(3)), [][4]float64{calm, {102, 105, 101, 104}, {104, 112, 103, 111}}, 0.3},
		{"stop before the bar cap", decision(long, bar(3)), [][4]float64{{100, 101, 90, 95}, {102, 105, 101, 104}, calm}, -1},
		{"short bar cap", decision(short, bar(2)), [][4]float64{{100, 101, 94, 95}, {95, 96, 88, 90}}, 0.4},
		{"close inside the first bar", decision(long, bar(1).Add(time.Minute)), [][4]float64{calm, calm}, -0.1},
		{"no cap for a trade stopped in its first bar", long, [][4]float64{calm, calm, {104, 112, 103, 111}}, 1},
		{"open at the newest bar", long, [][4]float64{calm, {102, 107, 101, 106}}, 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testutil.DB(t)
			// The range of the entry bar reaches both levels, and the twin must ignore it.
			for i, b := range append([][4]float64{{100, 200, 50, 100}}, tc.bars...) {
				exec(t, d, "INSERT INTO candles VALUES('X','M5',?,?,?,?,?,0)", db.TS(bar(i)), b[0], b[1], b[2], b[3])
			}
			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			m, err := loadMarket(t.Context(), tx, pair{"X", "M5"}, 5*time.Minute, entry)
			if err != nil {
				t.Fatal(err)
			}
			twins := m.twins(rand.New(rand.NewPCG(1, 1)), tc.trade, entry, entry)
			if len(twins) != 100 {
				t.Fatalf("%d twins", len(twins))
			}
			for _, w := range twins {
				if !w.at.Equal(entry) || !near(&w.r, tc.want) {
					t.Fatalf("twin %+v, want R %v", w, tc.want)
				}
			}
			// The newest bar is no entry.
			newest := bar(len(tc.bars) + 1)
			if twins := m.twins(rand.New(rand.NewPCG(1, 1)), tc.trade, newest, newest); twins != nil {
				t.Fatalf("entries at the newest bar: %+v", twins)
			}
		})
	}
}

func TestBarCapCountsStoredBars(t *testing.T) {
	d := testutil.DB(t)
	for i := range 9 {
		if i != 5 { // the missing bar
			exec(t, d, "INSERT INTO candles VALUES('X','M5',?1,?2,?2,?2,?2,0)", db.TS(bar(i)), 100+i)
		}
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	m, err := loadMarket(t.Context(), tx, pair{"X", "M5"}, 5*time.Minute, bar(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		at, till time.Time
		reason   string
		want     float64 // NaN for no twins
	}{
		// The twin enters at 101 and its next bars close at 101, 102 and 103. The trade was held for 15 minutes with two stored bars.
		{"two of three bars stored", bar(4), bar(7), "decision", 0.1},
		{"no stored bar in one bar length", bar(5), bar(6), "decision", math.NaN()},
		{"close inside the missing bar", bar(5), bar(6).Add(-time.Second), "decision", -0.1},
		{"stopped trade without a stored bar", bar(5), bar(6), "stop", 0.7},
	} {
		tr := trade{side: "long", closeReason: tc.reason, entryTime: tc.at, closeTime: tc.till, entryPrice: 101, stop: 91, spread: new(1.0)}
		twins := m.twins(rand.New(rand.NewPCG(1, 1)), tr, bar(1), bar(1))
		if math.IsNaN(tc.want) != (len(twins) == 0) {
			t.Errorf("%s: %d twins", tc.name, len(twins))
		}
		for _, w := range twins {
			if !near(&w.r, tc.want) {
				t.Fatalf("%s: twin %+v, want R %v", tc.name, w, tc.want)
			}
		}
	}
}

func TestIntervalWeighsEachTradeTheSame(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 21, flat(100))
	for n := range 20 {
		if n%2 == 1 {
			day(t, d, 1, n, -0.7)
			continue
		}
		day(t, d, 1, n, 1)
		book(t, d, paperTrade{key: fmt.Sprint("second", n), version: 1, at: hour(n, 10), till: hour(n, 12), exit: 105, reason: "decision", // R 0.4
			OpenInput: ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Spread: 1, Leverage: 10, Stop: 91, Granularity: new("H1")}})
	}
	row := scoreboard(t, d)[0]
	// A block that starts on an even day has 8 trades that sum to 3*1.4-2*0.7 = 2.8. Any other block has 7 that sum to 2*1.4-3*0.7 = 0.7.
	// As in alternate, the ends of the interval are four blocks of one kind: 0.7/7 = 0.1 and 2.8/8 = 0.35. Day means would give -0.14 to 0.14.
	if row.Trades != 30 || row.Days != 20 || row.Baseline == nil || !near(row.MeanR, 0.7/3) || !near(&row.Baseline.ExcessR, 1.0/3) {
		t.Fatalf("row %+v, baseline %+v", row, row.Baseline)
	}
	checkRange(t, "mean R", row.MeanRInterval, 0.1, 0.35)
	checkRange(t, "excess", &row.Baseline.ExcessRInterval, 0.2, 0.45)
}

func TestIntervalsNeedTwentyEntryDays(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 21, flat(100))
	for n := range 19 {
		day(t, d, 1, n, alternate(n, -0.05))
	}
	if row := scoreboard(t, d)[0]; row.Days != 19 || row.MeanRInterval != nil || row.Baseline != nil {
		t.Fatalf("19 days: %+v", row)
	}
	day(t, d, 1, 19, alternate(19, -0.05))
	board := scoreboard(t, d)
	row := board[0]
	if row.Days != 20 || row.Baseline == nil {
		t.Fatalf("20 days: %+v", row)
	}
	b := row.Baseline
	checkRange(t, "mean R", row.MeanRInterval, -0.15, 0.05)
	checkRange(t, "excess", &b.ExcessRInterval, -0.05, 0.15)
	// 20 * (2.8 / 1.96 * 0.1 / 0.05)^2 = 163.3
	if !near(row.MeanR, -0.05) || !near(&b.MeanR, -0.1) || !near(&b.ExcessR, 0.05) || b.TradesNeeded == nil || *b.TradesNeeded != 164 {
		t.Errorf("mean R %v, baseline %+v", *row.MeanR, b)
	}
	if again := scoreboard(t, d); !reflect.DeepEqual(again, board) {
		t.Errorf("second read: %+v, want %+v", again, board)
	}
}

func TestNoDifferenceWhenTheTrueExcessIsZero(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 21, flat(100))
	for n := range 20 {
		day(t, d, 1, n, alternate(n, -0.1)) // the mean of a random entry
	}
	b := scoreboard(t, d)[0].Baseline
	if b == nil || !near(&b.ExcessR, 0) || b.TradesNeeded != nil {
		t.Fatalf("baseline: %+v", b)
	}
	checkRange(t, "excess", &b.ExcessRInterval, -0.1, 0.1)
	if n := tradesNeeded(20, 0, [2]float64{-0.1, 0.1}); n != nil {
		t.Errorf("excess of 0 needs %d trades", *n)
	}
	if n := tradesNeeded(20, 0, [2]float64{}); n != nil {
		t.Errorf("excess of 0 without a spread needs %d trades", *n)
	}
}

func TestTradesNeededStaysASafeInteger(t *testing.T) {
	even := [2]float64{-7, 7} // with an excess of 10, the factor is 1
	if n := tradesNeeded(1<<53, 10, even); n != nil {
		t.Errorf("2^53: %d", *n)
	}
	if n := tradesNeeded(1<<53-1, 10, even); n == nil || *n != 9007199254740991 {
		t.Errorf("2^53-1: %v", n)
	}
}

func TestOtherRowsDoNotChangeARow(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 25, wave)
	hourly(t, d, "OTHER", 0, 25, wave)
	for n := range 20 {
		day(t, d, 2, n+3, alternate(n, 0))
	}
	want := scoreboard(t, d)[0]
	if want.Baseline == nil {
		t.Fatalf("no baseline: %+v", want)
	}
	for n := range 22 {
		day(t, d, 1, n, alternate(n, 0.3))
		book(t, d, paperTrade{key: fmt.Sprint("manual", n), at: hour(n, 5), till: hour(n, 6), exit: 105, reason: "test",
			OpenInput: ledger.OpenInput{Instrument: "OTHER", Side: "long", Notional: 100, Price: 100, Leverage: 10, Stop: 90, Granularity: new("H1")}})
	}
	board := scoreboard(t, d)
	if len(board) != 3 || !reflect.DeepEqual(board[0], want) || board[1].Baseline == nil {
		t.Errorf("board: %+v, want first %+v", board, want)
	}
	if manual := board[2]; manual.Name != nil || manual.Days != 22 || manual.MeanRInterval != nil || manual.Baseline != nil {
		t.Errorf("unattributed row: %+v", manual)
	}
}

func TestBaselineUsesTheBarsOfEachPair(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 21, flat(100))
	hourly(t, d, "OTHER", 0, 21, flat(1000))
	for n := range 20 {
		day(t, d, 1, n, 0.2)
		book(t, d, paperTrade{key: fmt.Sprint("other", n), version: 1, at: hour(n, 3), till: hour(n, 4), exit: 997 - 2, reason: "decision",
			OpenInput: ledger.OpenInput{Instrument: "OTHER", Side: "short", Notional: 100, Price: 1000, Spread: 3, Leverage: 10, Stop: 1007, Granularity: new("H1")}})
	}
	row := scoreboard(t, d)[0]
	b := row.Baseline
	// Twins lose 1 of 10 on X and 3 of 10 on OTHER. Each trade makes 0.2, so every day has a mean excess of 0.4.
	if b == nil || row.Trades != 40 || row.Days != 20 || !near(&b.MeanR, -0.2) || !near(&b.ExcessR, 0.4) {
		t.Fatalf("row %+v, baseline %+v", row, b)
	}
	checkRange(t, "excess", &b.ExcessRInterval, 0.4, 0.4)
	exec(t, d, "DELETE FROM candles WHERE instrument='OTHER'")
	if row := scoreboard(t, d)[0]; row.Baseline != nil || row.MeanRInterval == nil {
		t.Errorf("one pair without bars: %+v", row)
	}
}

func TestNoBaselineForATradeItCannotRepeat(t *testing.T) {
	for name, damage := range map[string]string{
		"no stored bars":      "DELETE FROM candles",
		"no bar in the hour":  "DELETE FROM candles WHERE substr(time,12,2)='09'",
		"no usable stop":      "UPDATE ledger_positions SET stop=entry_price WHERE id=21",
		"no granularity":      "UPDATE ledger_trades SET granularity=NULL WHERE id=21",
		"unknown granularity": "UPDATE ledger_trades SET granularity='D' WHERE id=21",
		"no spread":           "UPDATE ledger_journal SET context='{}' WHERE action='open' AND position_id=21",
		"spread is a word":    `UPDATE ledger_journal SET context='{"spread":"wide"}' WHERE action='open' AND position_id=21`,
		"spread is a string":  `UPDATE ledger_journal SET context='{"spread":"1"}' WHERE action='open' AND position_id=21`,
		"no bar while held":   "DELETE FROM candles WHERE time BETWEEN '2026-01-21T10' AND '2026-01-21T12'",
		"open above the high": "UPDATE candles SET high=99 WHERE time LIKE '2026-01-05T10%'",
		"low of zero":         "UPDATE candles SET low=0 WHERE time LIKE '2026-01-05T10%'",
		"negative close":      "UPDATE candles SET close=-1 WHERE time LIKE '2026-01-05T10%'",
		"infinite close":      "UPDATE candles SET close=9e999 WHERE time LIKE '2026-01-05T10%'",
		"close is a word":     "UPDATE candles SET close='n/a' WHERE time LIKE '2026-01-05T10%'",
	} {
		t.Run(name, func(t *testing.T) {
			d := seeded(t)
			hourly(t, d, "X", 0, 22, flat(100))
			for n := range 21 {
				day(t, d, 1, n, alternate(n, 0))
			}
			if row := scoreboard(t, d)[0]; row.Baseline == nil {
				t.Fatalf("before the damage: %+v", row)
			}
			exec(t, d, damage)
			if row := scoreboard(t, d)[0]; row.Days != 21 || row.MeanRInterval == nil || row.Baseline != nil {
				t.Errorf("row: %+v", row)
			}
		})
	}
	// An interval over the few days that hold an R would look too narrow.
	d := seeded(t)
	for n := range 20 {
		day(t, d, 1, n, alternate(n, 0))
	}
	exec(t, d, "UPDATE ledger_positions SET stop=entry_price WHERE id=20")
	if row := scoreboard(t, d)[0]; row.Days != 20 || row.MeanRInterval != nil || row.Baseline != nil {
		t.Errorf("19 days with R: %+v", row)
	}
}

// expiring is a context that ends after its error was read left times.
type expiring struct {
	context.Context
	left int
}

func (c *expiring) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestReplayStopsWithItsRequest(t *testing.T) {
	tr := trade{instrument: "X", side: "long", closeReason: "stop", granularity: new("M5"), entryTime: bar(1), closeTime: bar(1), entryPrice: 101, stop: 91, spread: new(1.0)}
	m := market{bars: []marketBar{{bar(0), bar(1), 100, 100, 100, 100}, {bar(1), bar(2), 100, 100, 100, 100}}}
	m.byHour[0] = []int{0}
	markets := map[pair]market{{"X", "M5"}: m} // loaded, so only the replay can notice the end
	for left, want := range []error{context.Canceled, context.Canceled, nil} {
		ctx := &expiring{t.Context(), left}
		if _, err := randomMeans(ctx, nil, rand.New(rand.NewPCG(1, 1)), []trade{tr, tr}, markets, bar(1)); !errors.Is(err, want) {
			t.Errorf("end after %d trades: %v, want %v", left, err, want)
		}
	}
}

func TestBaselineReportsADatabaseError(t *testing.T) {
	d := seeded(t)
	for n := range 20 {
		day(t, d, 1, n, alternate(n, 0))
	}
	exec(t, d, "ALTER TABLE candles RENAME TO gone")
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if board, err := readTrades(t.Context(), tx); err == nil {
		t.Errorf("board without a candle table: %+v", board)
	}
}

func TestBaselineStartsAtTheBalanceReset(t *testing.T) {
	d := seeded(t)
	// Every random entry before the reset hits its stop.
	hourly(t, d, "X", 0, 20, func(int) (float64, float64, float64, float64) { return 100, 100, 1, 100 })
	hourly(t, d, "X", 20, 41, flat(100))
	for n := range 20 {
		day(t, d, 1, n, 0.4)
	}
	if b := scoreboard(t, d)[0].Baseline; b == nil || !near(&b.MeanR, -1) {
		t.Fatalf("before the reset: %+v", b)
	}
	if err := ledger.ResetBalance(t.Context(), d, "reset", hour(19, 20)); err != nil {
		t.Fatal(err)
	}
	for n := 20; n < 39; n++ {
		day(t, d, 1, n, alternate(n, 0))
	}
	if row := scoreboard(t, d)[0]; row.Days != 19 || row.MeanRInterval != nil || row.Baseline != nil {
		t.Fatalf("19 days after the reset: %+v", row)
	}
	day(t, d, 1, 39, alternate(39, 0))
	row := scoreboard(t, d)[0]
	if row.Trades != 20 || row.Baseline == nil || !near(&row.Baseline.MeanR, -0.1) || !near(&row.Baseline.ExcessR, 0.1) {
		t.Fatalf("20 days after the reset: %+v, baseline %+v", row, row.Baseline)
	}
	checkRange(t, "mean R", row.MeanRInterval, -0.1, 0.1)
}
