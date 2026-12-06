package indicator

import "math"

// Axis is the engine axis snapshot (scripts/axis-snapshot.mjs) with five independent axes.
// The JSON keys are the Node keys; a nil pointer is a Node null.
type Axis struct {
	SchemaVersion int     `json:"schema_version"`
	At            string  `json:"at"`
	Instrument    string  `json:"instrument"`
	Granularity   string  `json:"granularity"`
	Flip          *string `json:"flip"`
	Axes          Axes    `json:"axes"`
}

type Axes struct {
	TrendStrength AxisTrendStrength `json:"trendStrength"`
	Direction     AxisDirection     `json:"direction"`
	Impulse       AxisImpulse       `json:"impulse"`
	Location      AxisLocation      `json:"location"`
	Exhaustion    AxisExhaustion    `json:"exhaustion"`
}

type AxisTrendStrength struct {
	ADX     *float64 `json:"adx"`
	Verdict *string  `json:"verdict"`
}

type AxisDirection struct {
	EMARegime *string `json:"emaRegime"`
	HTFM15    *string `json:"htfM15"`
	HTFH1     *string `json:"htfH1"`
	Verdict   *string `json:"verdict"`
}

type AxisImpulse struct {
	RangeATR    *float64 `json:"rangeAtr"`
	VolumeRatio *float64 `json:"volumeRatio"`
	Verdict     *string  `json:"verdict"`
}

type AxisLocation struct {
	VWAPDistPct *float64 `json:"vwapDistPct"`
	VWAPDistATR *float64 `json:"vwapDistAtr"`
	Verdict     *string  `json:"verdict"`
}

type AxisExhaustion struct {
	RSI     *float64 `json:"rsi"`
	Verdict *string  `json:"verdict"`
}

// jsRound is JavaScript Math.round(v*10**p)/10**p: a half rounds up toward +Infinity. Nil for a non-finite value.
func jsRound(v float64, p int) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	scale := math.Pow10(p)
	x := v * scale
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	r /= scale
	return &r
}

// str is nil for "", the Node null.
func str(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// AxisSnapshot reads completed bars only and is nil with fewer than 30 of them.
// flip is "", "buy" or "sell"; "" means no flip, so the alignment verdicts stay nil.
// Precondition, as for Summary: prices are finite and nonzero.
func AxisSnapshot(candles []Candle, instrument, granularity, flip string) *Axis {
	var done []Candle
	for _, c := range candles {
		if !c.Forming {
			done = append(done, c)
		}
	}
	if len(done) < 30 {
		return nil
	}
	closes := make([]float64, len(done))
	for i, c := range done {
		closes[i] = c.Close
	}
	bar := done[len(done)-1]
	dir := 0
	switch flip {
	case "buy":
		dir = 1
	case "sell":
		dir = -1
	}

	// With 30 bars the last ADX slot exists; it is NaN when no dx is set in its seed window, and NaN is neutral.
	adx := ADX(done, 14)
	adxNow := adx[len(adx)-1]
	ts := AxisTrendStrength{ADX: jsRound(adxNow, 1), Verdict: str("neutral")}
	if adxNow >= 25 {
		ts.Verdict = str("trending")
	} else if adxNow < 20 {
		ts.Verdict = str("ranging")
	}

	// A regime vote needs the full 50 and 200 closes, since EMA has no warm-up guard.
	regime := ""
	if len(closes) >= 200 {
		if lastOf(EMA(closes, 50)) >= lastOf(EMA(closes, 200)) {
			regime = "bull"
		} else {
			regime = "bear"
		}
	}
	var votes []int
	if regime != "" {
		votes = append(votes, map[string]int{"bull": 1, "bear": -1}[regime])
	}
	htfTrend := func(to string) *string {
		r := HTF(done, granularity, to, 10, 3)
		if r == nil {
			return nil
		}
		if r.Trend == "up" {
			votes = append(votes, 1)
		} else {
			votes = append(votes, -1)
		}
		return &r.Trend
	}
	d := AxisDirection{EMARegime: str(regime), HTFM15: htfTrend("M15"), HTFH1: htfTrend("H1")}
	if dir != 0 && len(votes) > 0 {
		agree := 0
		for _, v := range votes {
			if v == dir {
				agree++
			}
		}
		switch agree {
		case len(votes):
			d.Verdict = str("aligned")
		case 0:
			d.Verdict = str("counter")
		default:
			d.Verdict = str("mixed")
		}
	}

	atr := lastOf(ATR(done, 14))
	rangeATR := math.NaN()
	if atr > 0 {
		rangeATR = (bar.High - bar.Low) / atr
	}
	volRatio, volOK := VolumeRatio(done, 20)
	imp := AxisImpulse{RangeATR: jsRound(rangeATR, 2)}
	if volOK {
		imp.VolumeRatio = jsRound(volRatio, 2)
		if !math.IsNaN(rangeATR) {
			switch {
			case rangeATR >= 1 && volRatio >= 1.5:
				imp.Verdict = str("impulsive")
			case volRatio < 0.8:
				imp.Verdict = str("thin")
			default:
				imp.Verdict = str("neutral")
			}
		}
	}

	vwapNow := lastOf(VWAP(done))
	distPct, distATR := math.NaN(), math.NaN()
	if vwapNow != 0 {
		distPct = (bar.Close - vwapNow) / vwapNow * 100
	}
	if atr > 0 {
		distATR = (bar.Close - vwapNow) / atr
	}
	loc := AxisLocation{VWAPDistPct: jsRound(distPct, 3), VWAPDistATR: jsRound(distATR, 2)}
	if dir != 0 && !math.IsNaN(distPct) {
		loc.Verdict = str("counter")
		if (dir == 1 && distPct >= 0) || (dir == -1 && distPct <= 0) {
			loc.Verdict = str("aligned")
		}
	}

	rsiNow := lastOf(RSI(closes, 14))
	ex := AxisExhaustion{RSI: jsRound(rsiNow, 1)}
	if dir != 0 && !math.IsNaN(rsiNow) {
		ex.Verdict = str("clear")
		if (dir == 1 && rsiNow > 70) || (dir == -1 && rsiNow < 30) {
			ex.Verdict = str("veto")
		}
	}

	return &Axis{
		SchemaVersion: 1,
		At:            bar.Time,
		Instrument:    instrument,
		Granularity:   granularity,
		Flip:          str(flip),
		Axes:          Axes{ts, d, imp, loc, ex},
	}
}
