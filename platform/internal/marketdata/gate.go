package marketdata

import (
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// SignalWindow is the closed history used for flip detection and signal-bar ATR.
const SignalWindow = 500

var thinHours = map[string][]int{
	"WTICO/USD":  {4, 5, 22, 23},
	"XAU/USD":    {4, 21, 22, 23},
	"XAG/USD":    {0, 21, 22, 23},
	"NATGAS/USD": {3, 4, 22, 23},
	"SPX500/USD": {3, 4, 5, 6},
	"EUR/USD":    {4, 21, 22, 23},
}

// NoTradeReason expects closed bars of this pair through at (the signal bar start).
// A missing signal bar disables only the spread check.
func NoTradeReason(values map[string]any, inst, gran string, at time.Time, cs []Candle) string {
	if values[settings.NoTradeGate] == false {
		return ""
	}
	var reasons []string
	if i := len(cs) - 1; i >= 10 && cs[i].Time.Equal(at) && cs[i].Complete && cs[i].Spread > 0 && finite(cs[i].Spread) {
		atr := indicator.ATR(IndicatorCandles(cs), 10)[i]
		if atr > 0 && finite(atr) && spreadWide(cs, atr, cs[i].Spread) {
			reasons = append(reasons, "spread wide")
		}
	}
	if bar, err := domain.GranularityDuration(gran); err == nil && slices.Contains(thinHours[inst], at.Add(bar).UTC().Hour()) {
		reasons = append(reasons, "thin hour")
	}
	return strings.Join(reasons, ", ")
}

// Near the threshold, subtraction of two rounded prices can flip the comparison.
// The tolerance selects exact arithmetic only. It never exempts a wider spread.
func spreadWide(cs []Candle, atr, spread float64) bool {
	limit := 0.2 * (1.5 * atr)
	var scale float64
	for i := 1; i < len(cs); i++ {
		scale = max(scale, math.Abs(cs[i].High), math.Abs(cs[i].Low), math.Abs(cs[i-1].Close))
	}
	if math.Abs(spread-limit) > scale*1e-12 {
		return spread > limit
	}
	decimal := func(v float64) *big.Rat {
		r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'g', -1, 64))
		return r
	}
	// Wilder seeds with ten true ranges, then weights the prior ATR by nine.
	value, nine, ten := new(big.Rat), big.NewRat(9, 1), big.NewRat(10, 1)
	for i := 1; i < len(cs); i++ {
		h, l, prev := cs[i].High, cs[i].Low, cs[i-1].Close
		hi, lo := decimal(max(h, l, prev)), decimal(min(h, l, prev))
		if i > 10 {
			value.Mul(value, nine)
		}
		value.Add(value, hi.Sub(hi, lo))
		if i >= 10 {
			value.Quo(value, ten)
		}
	}
	return decimal(spread).Cmp(value.Mul(value, big.NewRat(3, 10))) > 0
}

// IndicatorCandles converts stored bars for the indicator package.
func IndicatorCandles(cs []Candle) []indicator.Candle {
	out := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		out[i] = indicator.Candle{Time: c.Time.Format(EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}
