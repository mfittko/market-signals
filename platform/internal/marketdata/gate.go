package marketdata

import (
	"slices"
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
		if atr > 0 && finite(atr) && cs[i].Spread > 0.2*(1.5*atr) {
			reasons = append(reasons, "spread wide")
		}
	}
	if bar, err := domain.GranularityDuration(gran); err == nil && slices.Contains(thinHours[inst], at.Add(bar).UTC().Hour()) {
		reasons = append(reasons, "thin hour")
	}
	return strings.Join(reasons, ", ")
}

// IndicatorCandles converts stored bars for the indicator package.
func IndicatorCandles(cs []Candle) []indicator.Candle {
	out := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		out[i] = indicator.Candle{Time: c.Time.Format(EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}
