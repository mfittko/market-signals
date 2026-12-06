// Package indicator computes the Node engine indicators (scripts/indicators.mjs) in Go.
// Each function keeps Node's operation order. An empty Node slot (null) is NaN.
package indicator

import "math"

// Candle is one OHLCV bar. Time is ISO-8601 UTC, as the engine writes it.
// Forming marks a bar that is not complete yet; the zero value is a completed bar.
// The caller sets Forming from the engine's `complete === false || partial === true`; JSON decoding never sets it.
type Candle struct {
	Time    string  `json:"time"`
	Open    float64 `json:"open"`
	High    float64 `json:"high"`
	Low     float64 `json:"low"`
	Close   float64 `json:"close"`
	Volume  float64 `json:"volume"`
	Forming bool    `json:"-"`
}

func empty(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

// EMA is seeded with the first value and has no warm-up gap.
func EMA(values []float64, period int) []float64 {
	out := make([]float64, len(values))
	if len(values) == 0 {
		return out
	}
	k := 2 / float64(period+1)
	out[0] = values[0]
	for i := 1; i < len(values); i++ {
		out[i] = values[i]*k + out[i-1]*(1-k)
	}
	return out
}

// RSI is Wilder's RSI. It is empty until index period; 50 when gains and losses are both 0, 100 when only losses are 0.
func RSI(closes []float64, period int) []float64 {
	out := empty(len(closes))
	if len(closes) <= period {
		return out
	}
	p := float64(period)
	var gain, loss float64
	for i := 1; i <= period; i++ {
		d := closes[i] - closes[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	gain /= p
	loss /= p
	value := func(g, l float64) float64 {
		if g == 0 && l == 0 {
			return 50
		}
		if l == 0 {
			return 100
		}
		return 100 - 100/(1+g/l)
	}
	out[period] = value(gain, loss)
	for i := period + 1; i < len(closes); i++ {
		d := closes[i] - closes[i-1]
		gain = (gain*(p-1) + math.Max(d, 0)) / p
		loss = (loss*(p-1) + math.Max(-d, 0)) / p
		out[i] = value(gain, loss)
	}
	return out
}

type MACDSeries struct{ Line, Signal, Hist []float64 }

// MACD uses the engine defaults: EMA 12 and 26, signal EMA 9.
func MACD(closes []float64) MACDSeries {
	fast, slow := EMA(closes, 12), EMA(closes, 26)
	line := make([]float64, len(closes))
	for i := range closes {
		line[i] = fast[i] - slow[i]
	}
	signal := EMA(line, 9)
	hist := make([]float64, len(closes))
	for i := range line {
		hist[i] = line[i] - signal[i]
	}
	return MACDSeries{line, signal, hist}
}

type Bands struct{ Mid, Upper, Lower, Width []float64 }

// Bollinger uses the engine defaults: period 20, 2 population standard deviations.
// Width is 2*mult*sd/mid and empty when mid is 0.
func Bollinger(closes []float64) Bands {
	const period, mult = 20, 2.0
	b := Bands{empty(len(closes)), empty(len(closes)), empty(len(closes)), empty(len(closes))}
	for i := period - 1; i < len(closes); i++ {
		win := closes[i-period+1 : i+1]
		var sum float64
		for _, x := range win {
			sum += x
		}
		m := sum / period
		var sq float64
		for _, x := range win {
			sq += (x - m) * (x - m)
		}
		sd := math.Sqrt(sq / period)
		b.Mid[i], b.Upper[i], b.Lower[i] = m, m+mult*sd, m-mult*sd
		if m != 0 {
			b.Width[i] = (2 * mult * sd) / m
		}
	}
	return b
}

// VWAP resets when the date prefix (first 10 characters) of Time changes.
// A slot with zero cumulative volume holds the typical price.
func VWAP(candles []Candle) []float64 {
	out := make([]float64, len(candles))
	var pv, vol float64
	day := ""
	for i, c := range candles {
		d := c.Time[:min(10, len(c.Time))]
		if i == 0 || d != day {
			day, pv, vol = d, 0, 0
		}
		typical := (c.High + c.Low + c.Close) / 3
		pv += typical * c.Volume
		vol += c.Volume
		if vol > 0 {
			out[i] = pv / vol
		} else {
			out[i] = typical
		}
	}
	return out
}

// ATR is Wilder's ATR, empty until index period.
func ATR(candles []Candle, period int) []float64 {
	out := empty(len(candles))
	if len(candles) <= period {
		return out
	}
	p := float64(period)
	tr := func(i int) float64 {
		c, prev := candles[i], candles[i-1].Close
		return math.Max(c.High-c.Low, math.Max(math.Abs(c.High-prev), math.Abs(c.Low-prev)))
	}
	var sum float64
	for i := 1; i <= period; i++ {
		sum += tr(i)
	}
	out[period] = sum / p
	for i := period + 1; i < len(candles); i++ {
		// float64() keeps arm64 from fusing the multiply-add; Node rounds the product first.
		out[i] = (float64(out[i-1]*(p-1)) + tr(i)) / p
	}
	return out
}

// VolumeRatio is the last bar's volume over the mean volume of the previous period bars.
// ok is false with fewer than period+1 bars or a mean of 0 or less.
func VolumeRatio(candles []Candle, period int) (float64, bool) {
	n := len(candles)
	if n < period+1 {
		return 0, false
	}
	var sum float64
	for _, c := range candles[n-period-1 : n-1] {
		sum += c.Volume
	}
	avg := sum / float64(period)
	if avg <= 0 {
		return 0, false
	}
	return candles[n-1].Volume / avg, true
}
