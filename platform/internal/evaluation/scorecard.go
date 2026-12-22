package evaluation

import (
	"context"
	"database/sql"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/fill"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/research"
)

// The comparison with random entries. The values are fixed before the first trade, so no result can tune them.
const (
	minEntryDays  = 20
	twinsPerTrade = 100
	blockDays     = 5
	bootstrapReps = 1000
	baselineSeed  = 1
)

// Baseline compares the trades of a strategy version with random entries.
type Baseline struct {
	MeanR           float64    `json:"meanR"`           // mean R of the random entries
	ExcessR         float64    `json:"excessR"`         // mean R of the trades minus MeanR
	ExcessRInterval [2]float64 `json:"excessRInterval"` // 95% interval
	TradesNeeded    *int64     `json:"tradesNeeded"`    // for 80% power at the 5% level, null for an excess of 0

	excessR99 [2]float64 // 99% interval of ExcessR, for the weekly review only
}

type pair struct{ instrument, granularity string }

type marketBar struct {
	opens, closes          time.Time
	open, high, low, close float64
}

// market holds the stored bars of one pair, oldest first.
type market struct {
	bars   []marketBar
	byHour [24][]int // the bars a twin can enter at, by the UTC hour of their close; the newest bar is none
}

// twin is a random entry with the terms and the exit rule of one trade.
type twin struct {
	at          time.Time
	entry, stop float64
	target      *float64
	r           float64
}

// addBaselines sets the interval and the baseline of each row that has a strategy and enough entry days.
// Each row has its own random stream, so no other row can change its numbers. Another row can remove its baseline: an
// unusable bar since the first entry of any version removes the baseline of every version on that pair.
func addBaselines(ctx context.Context, d *sql.Tx, board []ScoreRow) error {
	var first time.Time
	for _, row := range board {
		for _, t := range row.trades {
			if row.Name != nil && (first.IsZero() || t.entryTime.Before(first)) {
				first = t.entryTime
			}
		}
	}
	markets := map[pair]market{}
	for i := range board {
		row := &board[i]
		if row.Name == nil {
			continue
		}
		var rs []float64
		var dates []string
		for _, t := range row.trades {
			if t.r != nil && finitePct(*t.r) != nil {
				rs = append(rs, *t.r)
				dates = append(dates, t.entry[:len(time.DateOnly)])
			}
		}
		days := slices.Compact(slices.Sorted(slices.Values(dates)))
		if len(days) < minEntryDays {
			continue
		}
		day := make([]int, len(dates))
		for k, date := range dates {
			day[k], _ = slices.BinarySearch(days, date)
		}
		rng := rand.New(rand.NewPCG(baselineSeed, baselineSeed))
		reps := research.DayBlocks(rng, len(days), blockDays, bootstrapReps)
		mean, interval, _ := meanInterval(rs, day, len(days), reps)
		row.MeanRInterval = &interval
		if len(rs) < len(row.trades) {
			continue
		}
		random, err := randomMeans(ctx, d, rng, row.trades, markets, first)
		if err != nil {
			return err
		}
		if random == nil {
			continue
		}
		excess := make([]float64, len(rs))
		for k := range rs {
			excess[k] = rs[k] - random[k]
		}
		b := &Baseline{}
		b.ExcessR, b.ExcessRInterval, b.excessR99 = meanInterval(excess, day, len(days), reps)
		b.MeanR = mean - b.ExcessR
		b.TradesNeeded = tradesNeeded(len(rs), b.ExcessR, b.ExcessRInterval)
		row.Baseline = b
	}
	return nil
}

// meanInterval returns the mean of vals and its 95% and 99% block-bootstrap intervals. day is the entry-day index of each value.
func meanInterval(vals []float64, day []int, days int, reps [][]int) (mean float64, ci95, ci99 [2]float64) {
	var total float64
	sum, n := make([]float64, days), make([]float64, days)
	for i, v := range vals {
		total += v
		sum[day[i]] += v
		n[day[i]]++
	}
	means := make([]float64, len(reps))
	for i, rep := range reps {
		var s, c float64
		for _, k := range rep {
			s += sum[k]
			c += n[k]
		}
		means[i] = s / c
	}
	mean = total / float64(len(vals))
	narrow, wide := research.PercentileInterval(mean, means, 95), research.PercentileInterval(mean, means, 99)
	return mean, [2]float64{narrow.Lo, narrow.Hi}, [2]float64{wide.Lo, wide.Hi}
}

// tradesNeeded is null for an excess of 0 and for a number that JSON cannot carry exactly.
func tradesNeeded(trades int, excess float64, interval [2]float64) *int64 {
	half := (interval[1] - interval[0]) / 2
	n := math.Ceil(float64(trades) * math.Pow(2.8/1.96*half/math.Abs(excess), 2))
	if !(n < 1<<53) {
		return nil
	}
	return new(int64(n))
}

// randomMeans returns the mean R of the twins of each trade, or nil when a trade has no terms or no twins.
// It loads each pair once, from the bar that closes at first.
func randomMeans(ctx context.Context, d *sql.Tx, rng *rand.Rand, trades []trade, markets map[pair]market, first time.Time) ([]float64, error) {
	from, to := trades[0].entryTime, trades[0].closeTime
	for _, t := range trades {
		if t.entryTime.Before(from) {
			from = t.entryTime
		}
		if t.closeTime.After(to) {
			to = t.closeTime
		}
	}
	out := make([]float64, len(trades))
	for i, t := range trades {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t.granularity == nil || t.spread == nil {
			return nil, nil
		}
		length, err := domain.GranularityDuration(*t.granularity)
		if err != nil {
			return nil, nil // An unknown bar length gives no close times to compare.
		}
		p := pair{t.instrument, *t.granularity}
		m, ok := markets[p]
		if !ok {
			if m, err = loadMarket(ctx, d, p, length, first); err != nil {
				return nil, err
			}
			markets[p] = m
		}
		twins := m.twins(rng, t, from, to)
		if len(twins) == 0 {
			return nil, nil
		}
		for _, w := range twins {
			out[i] += w.r / float64(len(twins))
		}
	}
	return out, nil
}

// loadMarket returns no bars when one of them has no usable price, so no twin can draw or cross it.
func loadMarket(ctx context.Context, d *sql.Tx, p pair, length time.Duration, first time.Time) (market, error) {
	var m market
	rows, err := d.QueryContext(ctx, `SELECT time,open,high,low,close FROM candles
		WHERE instrument=? AND granularity=? AND time>=? ORDER BY time`, p.instrument, p.granularity, db.TS(first.Add(-length)))
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var b marketBar
		if err := rows.Scan(&b.opens, &b.open, &b.high, &b.low, &b.close); err != nil {
			return market{}, rows.Err() // A value that is no number fails only the scan, a database error is also in rows.Err.
		}
		if ledger.CheckBar(ledger.Bar{Time: b.opens, Open: b.open, High: b.high, Low: b.low}) != nil || !(b.close > 0) || math.IsInf(b.close, 1) {
			return market{}, nil
		}
		b.closes = b.opens.Add(length)
		m.bars = append(m.bars, b)
	}
	for i := range len(m.bars) - 1 {
		h := m.bars[i].closes.UTC().Hour()
		m.byHour[h] = append(m.byHour[h], i)
	}
	return m, rows.Err()
}

// twins draws the random entries of t between from and to. It returns none when no bar qualifies or the bar cap is unknown.
func (m market) twins(rng *rand.Rand, t trade, from, to time.Time) []twin {
	hour := m.byHour[t.entryTime.UTC().Hour()]
	lo := sort.Search(len(hour), func(i int) bool { return !m.bars[hour[i]].closes.Before(from) })
	hi := sort.Search(len(hour), func(i int) bool { return m.bars[hour[i]].closes.After(to) })
	if lo >= hi {
		return nil
	}
	newest := len(m.bars) - 1
	held := newest
	if t.closeReason != "stop" && t.closeReason != "target" {
		opened := sort.Search(len(m.bars), func(i int) bool { return !m.bars[i].opens.Before(t.entryTime) })
		closed := sort.Search(len(m.bars), func(i int) bool { return m.bars[i].closes.After(t.closeTime) })
		held = max(0, closed-opened)
		if held == 0 && t.closeTime.Sub(t.entryTime) >= m.bars[0].closes.Sub(m.bars[0].opens) {
			return nil // The bars of the holding period are missing, so the cap is unknown.
		}
	}
	out := make([]twin, twinsPerTrade)
	for k := range out {
		i := hour[lo+rng.IntN(hi-lo)]
		b := m.bars[i]
		w := twin{at: b.closes, entry: ledger.EntryPrice(t.side, b.close, *t.spread)}
		w.stop = w.entry + (t.stop - t.entryPrice)
		if t.target != nil {
			w.target = new(w.entry + (*t.target - t.entryPrice))
		}
		exit := b.close
		for _, b := range m.bars[i+1 : min(i+held, newest)+1] {
			price, reason := fill.Check(t.side == "long", w.stop, w.target, b.open, b.high, b.low)
			if reason != "" {
				exit = price
				break
			}
			exit = b.close
		}
		w.r = (exit - w.entry) / math.Abs(t.entryPrice-t.stop)
		if t.side == "short" {
			w.r = -w.r
		}
		out[k] = w
	}
	return out
}
