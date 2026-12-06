package indicator

import (
	"math"
	"time"
)

// Impulse is one volume impulse (detectHistoricalImpulses in scripts/supertrend.mjs).
type Impulse struct {
	Time      string  `json:"time"`
	Direction string  `json:"direction"`
	VolRatio  float64 `json:"volRatio"`
	Price     float64 `json:"price"`
}

// Impulses scans every bar from index period+1: the bar and the one before it each carry volume
// at least mult times the mean volume of the period bars before the pair and share a nonzero body
// direction. A hit within cooldown bars of the previous hit is skipped. Callers pass completed bars.
// Precondition: period >= 1, as the engine's impulse settings guarantee; a negative period panics.
func Impulses(candles []Candle, mult float64, period, cooldown int) []Impulse {
	out := []Impulse{}
	hit, lastHit := false, 0
	for i := period + 1; i < len(candles); i++ {
		if hit && i-lastHit <= cooldown {
			continue
		}
		var sum float64
		for _, c := range candles[i-1-period : i-1] {
			sum += c.Volume
		}
		avg := sum / float64(period)
		prev, bar := candles[i-1], candles[i]
		dir := sign(prev.Close - prev.Open)
		if !(avg > 0) || dir == 0 || dir != sign(bar.Close-bar.Open) || prev.Volume < mult*avg || bar.Volume < mult*avg {
			continue
		}
		d := "up"
		if dir < 0 {
			d = "down"
		}
		out = append(out, Impulse{bar.Time, d, toFixed(bar.Volume/avg, 2), bar.Close})
		hit, lastHit = true, i
	}
	return out
}

func sign(v float64) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

// QuoteResult is the chart quote (buildQuote in scripts/lib/chart-maths.mjs). A nil pointer is a Node null.
type QuoteResult struct {
	Last         float64  `json:"last"`
	Time         string   `json:"time"`
	Change1hPct  *float64 `json:"change1hPct"`
	Change24hPct *float64 `json:"change24hPct"`
	DayHigh      float64  `json:"dayHigh"`
	DayLow       float64  `json:"dayLow"`
	Supertrend   *QuoteST `json:"supertrend"`
}

type QuoteST struct {
	Value   float64 `json:"value"`
	Trend   string  `json:"trend"`
	DistPct float64 `json:"distPct"`
}

// Quote runs over every bar it gets, the forming tail included, and is nil for no bars.
// change1hPct compares with the first bar at or after the last bar's time minus 60 minutes,
// change24hPct with the first bar. The day covers bars whose time starts with the last bar's
// date prefix (its first 10 characters), as the engine matches it.
// Precondition, as for Summary: prices are finite and nonzero.
func Quote(candles []Candle) *QuoteResult {
	if len(candles) == 0 {
		return nil
	}
	last := candles[len(candles)-1]
	pct := func(ref Candle) *float64 {
		if ref.Close == 0 || math.IsNaN(ref.Close) {
			return nil
		}
		v := toFixed((last.Close-ref.Close)/ref.Close*100, 2)
		return &v
	}
	hourAgo := candles[0]
	// An unparsable time compares false, like NaN from Date.parse, so the first bar stays the reference.
	if lastT, err := time.Parse(time.RFC3339, last.Time); err == nil {
		from := lastT.UnixMilli() - 60*60000
		for _, c := range candles {
			if t, err := time.Parse(time.RFC3339, c.Time); err == nil && t.UnixMilli() >= from {
				hourAgo = c
				break
			}
		}
	}
	q := &QuoteResult{
		Last: last.Close, Time: last.Time,
		Change1hPct: pct(hourAgo), Change24hPct: pct(candles[0]),
		DayHigh: math.Inf(-1), DayLow: math.Inf(1),
	}
	day := last.Time[:min(10, len(last.Time))]
	for _, c := range candles {
		if len(c.Time) >= len(day) && c.Time[:len(day)] == day {
			q.DayHigh, q.DayLow = math.Max(q.DayHigh, c.High), math.Min(q.DayLow, c.Low)
		}
	}
	if len(candles) >= 15 {
		if bars, err := Supertrend(candles, 10, 3); err == nil {
			cur := bars[len(bars)-1]
			q.Supertrend = &QuoteST{toFixed(cur.Value, 4), cur.Trend, toFixed((last.Close-cur.Value)/last.Close*100, 2)}
		}
	}
	return q
}

// STPoint is one bar of the chart Supertrend series.
type STPoint struct {
	Time  string  `json:"time"`
	Value float64 `json:"value"`
	Trend string  `json:"trend"`
}

// SupertrendSeries is one point per bar past the Supertrend warm-up, empty below 15 candles.
func SupertrendSeries(candles []Candle) []STPoint {
	out := []STPoint{}
	if len(candles) < 15 {
		return out
	}
	bars, err := Supertrend(candles, 10, 3)
	if err != nil {
		return out
	}
	for i, b := range bars {
		if b.Valid {
			out = append(out, STPoint{candles[i].Time, toFixed(b.Value, 4), b.Trend})
		}
	}
	return out
}
