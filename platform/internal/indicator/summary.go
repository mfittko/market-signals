package indicator

import "math"

// summarySwing is the bar count of the recent-extremes window.
const summarySwing = 20

// SummaryResult is the engine indicator summary (scripts/lib/indicator-summary.mjs) with its default swing of 20.
// The JSON keys are the Node keys. For finite candles a pointer is nil where Node writes null;
// Volume.Last is 0 where Node writes null for a bar without volume.
type SummaryResult struct {
	AsOf        string          `json:"asOf"`
	Close       float64         `json:"close"`
	ATR14       float64         `json:"atr14"`
	ATRPct      *float64        `json:"atrPct"`
	BarRangeATR *float64        `json:"barRangeAtr"`
	RSI14       float64         `json:"rsi14"`
	EMA         SummaryEMA      `json:"ema"`
	Bollinger   *SummaryBands   `json:"bollinger"`
	MACDHist    float64         `json:"macdHist"`
	VWAP        float64         `json:"vwap"`
	Volume      SummaryVolume   `json:"volume"`
	Extremes    SummaryExtremes `json:"extremes"`
}

type SummaryEMA struct {
	EMA20  float64  `json:"ema20"`
	EMA50  *float64 `json:"ema50"`
	EMA200 *float64 `json:"ema200"`
}

type SummaryBands struct {
	Upper float64  `json:"upper"`
	Lower float64  `json:"lower"`
	PctB  *float64 `json:"pctB"`
}

type SummaryVolume struct {
	Last    float64  `json:"last"`
	Ratio20 *float64 `json:"ratio20"`
}

// SummaryExtremes covers the last summarySwing completed bars; the day fields cover the last bar's UTC date.
type SummaryExtremes struct {
	Window        int      `json:"window"`
	High          float64  `json:"high"`
	Low           float64  `json:"low"`
	BarsSinceHigh int      `json:"barsSinceHigh"`
	BarsSinceLow  int      `json:"barsSinceLow"`
	HighATR       *float64 `json:"highAtr"`
	LowATR        float64  `json:"lowAtr"`
	DayHigh       float64  `json:"dayHigh"`
	DayLow        float64  `json:"dayLow"`
}

// lastOf is the last finite slot, NaN when there is none (Node null).
func lastOf(xs []float64) float64 {
	for i := len(xs) - 1; i >= 0; i-- {
		if !math.IsNaN(xs[i]) && !math.IsInf(xs[i], 0) {
			return xs[i]
		}
	}
	return math.NaN()
}

// rounded is toFixed, nil for a non-finite value.
func rounded(v float64, d int) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := toFixed(v, d)
	return &r
}

// Summary reads completed bars only and is nil with fewer than 15 of them.
// Every ratio keeps Node's operation order, so the rounded digits match.
// Precondition: prices and volume are finite; a non-finite value can make json.Marshal fail and the result differ from Node.
func Summary(candles []Candle) *SummaryResult {
	var done []Candle
	for _, c := range candles {
		if !c.Forming {
			done = append(done, c)
		}
	}
	if len(done) < 15 {
		return nil
	}
	closes := make([]float64, len(done))
	for i, c := range done {
		closes[i] = c.Close
	}
	bar := done[len(done)-1]
	atr := lastOf(ATR(done, 14))
	// per is the signed distance from the close in ATR, NaN when ATR is not positive.
	per := func(v float64) float64 {
		if atr > 0 {
			return (v - bar.Close) / atr
		}
		return math.NaN()
	}

	s := &SummaryResult{
		AsOf:     bar.Time,
		Close:    bar.Close,
		ATR14:    toFixed(atr, 4),
		RSI14:    toFixed(lastOf(RSI(closes, 14)), 1),
		EMA:      SummaryEMA{EMA20: toFixed(lastOf(EMA(closes, 20)), 4)},
		MACDHist: toFixed(lastOf(MACD(closes).Hist), 5),
		VWAP:     toFixed(lastOf(VWAP(done)), 4),
		Volume:   SummaryVolume{Last: bar.Volume},
	}
	if atr > 0 {
		s.ATRPct = rounded(atr/bar.Close*100, 3)
		s.BarRangeATR = rounded((bar.High-bar.Low)/atr, 2)
	}
	if len(closes) >= 50 {
		s.EMA.EMA50 = rounded(lastOf(EMA(closes, 50)), 4)
	}
	if len(closes) >= 200 {
		s.EMA.EMA200 = rounded(lastOf(EMA(closes, 200)), 4)
	}
	b := Bollinger(closes)
	if up, dn := lastOf(b.Upper), lastOf(b.Lower); !math.IsNaN(up) && !math.IsNaN(dn) {
		s.Bollinger = &SummaryBands{toFixed(up, 4), toFixed(dn, 4), rounded((bar.Close-dn)/(up-dn), 2)}
	}
	if v, ok := VolumeRatio(done, 20); ok {
		s.Volume.Ratio20 = rounded(v, 2)
	}

	win := done[max(0, len(done)-summarySwing):]
	x := SummaryExtremes{Window: len(win), High: math.Inf(-1), Low: math.Inf(1), DayHigh: math.Inf(-1), DayLow: math.Inf(1)}
	var hiAt, loAt int
	for i, c := range win {
		// >= and <= keep the most recent bar at the extreme, like lastIndexOf.
		if c.High >= x.High {
			x.High, hiAt = c.High, i
		}
		if c.Low <= x.Low {
			x.Low, loAt = c.Low, i
		}
	}
	x.BarsSinceHigh, x.BarsSinceLow = len(win)-1-hiAt, len(win)-1-loAt
	x.HighATR = rounded(per(x.High), 2)
	if l := per(x.Low); !math.IsNaN(l) {
		x.LowATR = toFixed(-l, 2) // Node rounds -null to 0, so LowATR stays 0 without a positive ATR
	}
	day := bar.Time[:min(10, len(bar.Time))]
	for _, c := range done {
		if c.Time[:min(10, len(c.Time))] == day {
			x.DayHigh, x.DayLow = math.Max(x.DayHigh, c.High), math.Min(x.DayLow, c.Low)
		}
	}
	s.Extremes = x
	return s
}
