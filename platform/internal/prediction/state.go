package prediction

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

var words = map[string]string{"M1": "1-minute", "M5": "5-minute", "M15": "15-minute", "M30": "30-minute", "H1": "1-hour", "H4": "4-hour"}

func questions(r *Run) map[string]any {
	horizon := fmt.Sprintf("the next %d %s candles", r.HorizonBars, words[r.Granularity])
	return map[string]any{
		"action": map[string]any{
			"type": "choice", "instructions": "Given only this chart state, should a trader enter now, judged over " + horizon + "?",
			"criteria": map[string]string{
				"long":     "Enter long: price is more likely to rise than fall over " + horizon,
				"short":    "Enter short: price is more likely to fall than rise over " + horizon,
				"no_trade": "Stay out: no clear edge, or the signals conflict",
			},
		},
		"setup_quality": map[string]any{
			"type": "score", "instructions": "How clean is the setup for the direction the state favours?",
			"criteria": []string{"No setup", "Weak", "Moderate", "Strong", "Textbook"},
		},
		"trend_confirmed": map[string]string{"type": "noul", "instructions": "Do the indicators agree with the supertrend direction?"},
	}
}

func band(v float64, edges []float64, labels ...string) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "unknown"
	}
	for i, edge := range edges {
		if v < edge {
			return labels[i]
		}
	}
	return labels[len(edges)]
}

func ema(s *indicator.SummaryResult) string {
	if s.EMA.EMA50 == nil {
		return band(s.Close, []float64{s.EMA.EMA20}, "below EMA20", "above EMA20")
	}
	a, b := s.EMA.EMA20, *s.EMA.EMA50
	return band(s.Close, []float64{min(a, b), max(a, b)}, "below EMA20 and EMA50", "between EMA20 and EMA50", "above EMA20 and EMA50")
}

func chartState(r *Run, candles []indicator.Candle, elapsed, duration time.Duration) map[string]string {
	// Jev includes the forming bar in the chart summary but not higher-timeframe trends.
	bars := slices.Clone(candles)
	for i := range bars {
		bars[i].Forming = false
	}
	s := indicator.Summary(bars)
	i := len(bars) - 1
	bar := bars[i]
	st, _ := indicator.Supertrend(bars, 10, 3) // Summary's 15-bar minimum covers the 12-bar warm-up.
	trend := "bullish, "
	if st[i].Trend == "down" {
		trend = "bearish, "
	}
	age := "no flip in view"
	if flips := indicator.Flips(bars, st); len(flips) > 0 {
		age = band(float64(i-flips[len(flips)-1].Index), []float64{1, 4, 21}, "flipped on this bar", "flipped recently", "established trend", "long-running trend")
	}
	phase := "closed"
	if r.Forming {
		phase = band(float64(elapsed)/float64(duration), []float64{1.0 / 3, 2.0 / 3}, "forming, just opened", "forming, mid-bar", "forming, nearly closed")
	}
	shape := "green"
	if bar.Close < bar.Open {
		shape = "red"
	}
	if s.BarRangeATR != nil {
		shape += " " + band(*s.BarRangeATR, []float64{0.5, 1.5}, "small", "normal-size", "large")
	}
	at := 0.5
	if bar.High > bar.Low {
		at = (bar.Close - bar.Low) / (bar.High - bar.Low)
	}
	high := s.Extremes.HighATR != nil && *s.Extremes.HighATR < 1
	low := s.Extremes.LowATR < 1
	recent := "inside the 20-bar range"
	switch {
	case high && low:
		recent = "inside a tight 20-bar range"
	case high:
		recent = "near the 20-bar high"
	case low:
		recent = "near the 20-bar low"
	}
	state := map[string]string{
		"instrument": r.Instrument, "timeframe": words[r.Granularity], "current_candle": phase,
		"supertrend": trend + age, "price_vs_ema": ema(s),
		"price_vs_vwap": band(s.Close-s.VWAP, []float64{0}, "below VWAP", "above VWAP"),
		"rsi":           band(s.RSI14, []float64{30, 45, 55, 70}, "oversold", "weak", "neutral", "strong", "overbought"),
		"macd":          band(s.MACDHist, []float64{0}, "histogram negative", "histogram positive"),
		"bollinger":     "unknown", "volume": "unknown", "recent_range": recent,
		"candle_shape": shape + ", trading " + band(at, []float64{0.25, 0.75}, "near its low", "mid-range", "near its high"),
	}
	if s.Bollinger != nil && s.Bollinger.PctB != nil {
		state["bollinger"] = band(*s.Bollinger.PctB, []float64{0, 0.2, 0.8, 1}, "below the lower band", "near the lower band", "mid-band", "near the upper band", "above the upper band")
	}
	if s.Volume.Ratio20 != nil {
		state["volume"] = band(*s.Volume.Ratio20, []float64{0.7, 1.3, 2}, "below average", "average", "above average", "very high")
	}
	for _, g := range []string{"M15", "H1"} {
		d, _ := domain.GranularityDuration(g)
		if d <= duration {
			continue
		}
		label := "not enough history"
		if h := indicator.HTF(candles, r.Granularity, g, 10, 3); h != nil {
			label = h.Trend + "trend"
		}
		state["trend_"+strings.ReplaceAll(words[g], "-", "_")] = label
	}
	return state
}
