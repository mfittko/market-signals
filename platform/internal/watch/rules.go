package watch

import (
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/say"
)

const (
	beyondATR     = 0.3
	highVolume    = 1.5
	quietVolume   = 0.8
	overbought    = 70
	oversold      = 30
	volumeBars    = 20 // also the bars of the extreme
	maxConfirmed  = 2
	maxPullbacks  = 1
	confirmWithin = 30 * time.Minute
)

// Alert identifies a stored signal.
type Alert struct {
	Granularity string    `json:"granularity"`
	BarTime     time.Time `json:"barTime"`
	Kind        string    `json:"kind"`
	Signal      string    `json:"signal"`
}

// Inputs are the unrounded numbers behind one decision, as of the decided bar. A missing input is nil.
type Inputs struct {
	Judged      Alert    `json:"judged"`
	Line        *float64 `json:"line"` // supertrend line of the judged alert
	Supertrend  *float64 `json:"supertrend"`
	Trend       *string  `json:"trend"`
	ATR         *float64 `json:"atr"`
	VolumeRatio *float64 `json:"volumeRatio"`
	RSI         *float64 `json:"rsi"`
	Extreme     *float64 `json:"extreme"` // high of the 20 bars before the bar, or their low for a down watch
	ImpulseOpen *float64 `json:"impulseOpen"`
	Muted       string   `json:"muted,omitempty"` // the no-trade reason that kept the message of the decision back
}

// progress is what a watch knows before the decided bar.
type progress struct {
	opening              Alert
	openedAt             time.Time
	confirmed, pullbacks int
}

// decide applies the first matching rule to the last bar. times holds the open time of each bar.
func decide(bars []indicator.Candle, times []time.Time, p progress, judged Alert) (string, Inputs, error) {
	in := Inputs{Judged: judged}
	opening, err := domain.GranularityDuration(p.opening.Granularity)
	if err != nil {
		return "", in, err
	}
	alertBar, err := domain.GranularityDuration(judged.Granularity)
	if err != nil {
		return "", in, err
	}
	n := len(bars) - 1
	bar := bars[n]
	direction, side := "up", 1.0
	edge, far := bar.High, bar.Low
	if p.opening.Signal == "sell" {
		direction, side = "down", -1
		edge, far = far, edge
	}

	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.Close
	}
	atr := indicator.ATR(bars, 14)
	in.ATR, in.RSI = known(atr[n]), known(indicator.RSI(closes, 14)[n])
	ratio := func(i int) *float64 {
		if v, ok := indicator.VolumeRatio(bars[:i+1], volumeBars); ok {
			return &v
		}
		return nil
	}
	in.VolumeRatio = ratio(n)
	// An error means fewer bars than the supertrend needs, so its inputs are missing.
	st, err := indicator.Supertrend(bars, 10, 3)
	if err == nil {
		in.Supertrend, in.Trend = &st[n].Value, &st[n].Trend
	}
	if n >= volumeBars {
		v := math.Inf(-int(side))
		for _, b := range bars[n-volumeBars : n] {
			if side > 0 {
				v = max(v, b.High)
			} else {
				v = min(v, b.Low)
			}
		}
		in.Extreme = &v
	}
	// A first window bar after the impulse start means that the window can lack the impulse bars.
	start := p.opening.BarTime.Add(-opening)
	if i := slices.IndexFunc(times, func(t time.Time) bool { return !t.Before(start) }); i > 0 || (i == 0 && times[0].Equal(start)) {
		in.ImpulseOpen = &bars[i].Open
	}

	alertTrend, alertSide := "up", 1.0
	if judged.Signal == "sell" {
		alertTrend, alertSide = "down", -1
	}
	alertClose := judged.BarTime.Add(alertBar)
	line := func(i int) *float64 {
		for ; i >= 0 && st != nil; i-- {
			if st[i].Valid && st[i].Trend == alertTrend {
				return &st[i].Value
			}
			if times[i].Before(alertClose) { // the bar on which the alert closed
				break
			}
		}
		return nil
	}
	in.Line = line(n)
	beyond := func(i int) bool {
		if i < 0 || times[i].Before(alertClose) || !(atr[i] > 0) {
			return false
		}
		l := line(i)
		return l != nil && (*l-bars[i].Close)*alertSide >= beyondATR*atr[i]
	}
	quietInside := func(i int) bool {
		if i < 1 {
			return false
		}
		v := ratio(i)
		return v != nil && *v < quietVolume && bars[i].Close >= bars[i-1].Low && bars[i].Close <= bars[i-1].High
	}
	stretched := in.RSI != nil && ((side > 0 && *in.RSI >= overbought) || (side < 0 && *in.RSI <= oversold))
	loud := in.VolumeRatio != nil && *in.VolumeRatio >= highVolume

	switch {
	case beyond(n) && (loud || beyond(n-1)):
		return "reversal", in, nil
	case p.confirmed > 0 && stretched && quietInside(n-1) && quietInside(n):
		return "exhausted", in, nil
	case in.ImpulseOpen != nil && (bar.Close-*in.ImpulseOpen)*side <= 0:
		return "retraced", in, nil
	case p.confirmed < maxConfirmed && loud && in.Extreme != nil && (edge-*in.Extreme)*side > 0:
		return "confirmed", in, nil
	case p.confirmed > 0 && p.pullbacks < maxPullbacks && in.Trend != nil && *in.Trend == direction && (far-*in.Supertrend)*side <= 0:
		return "pullback", in, nil
	case p.confirmed == 0 && !times[n].Add(time.Minute).Before(p.openedAt.Add(confirmWithin)):
		return "unconfirmed", in, nil
	}
	return "observe", in, nil
}

func known(v float64) *float64 {
	if math.IsNaN(v) {
		return nil
	}
	return &v
}

// catalogueWord translates a watch or signal word from the catalogue; an unknown word stays as it is.
func catalogueWord(lang, word string) string {
	switch word {
	case "UP":
		return say.Format(lang, "UP")
	case "DOWN":
		return say.Format(lang, "DOWN")
	case "buy":
		return say.Format(lang, "buy")
	case "sell":
		return say.Format(lang, "sell")
	case "BUY":
		return say.Format(lang, "BUY")
	case "SELL":
		return say.Format(lang, "SELL")
	case "high":
		return say.Format(lang, "high")
	case "low":
		return say.Format(lang, "low")
	case "flip":
		return say.Format(lang, "flip")
	case "impulse":
		return say.Format(lang, "impulse")
	}
	return word
}

// Message is the text of an update or a conclusion, "" for every other decision. Without a language it is the English
// text of the api answer; record passes the language of the push event.
func Message(w Watch, e Entry, lang ...string) string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	direction, opposite := "UP", "DOWN"
	extreme := "high"
	if w.Triggers[0].Signal == "sell" {
		direction, opposite = opposite, direction
		extreme = "low"
	}
	dir, opp, ext := catalogueWord(l, direction), catalogueWord(l, opposite), catalogueWord(l, extreme)
	price := func(v float64) string { return strconv.FormatFloat(indicator.ToFixed(v, 5), 'f', -1, 64) }
	text := func(what, why string) string {
		return say.Format(l, "%s %s @ %s: %s", w.Instrument, what, price(e.Close), why)
	}
	switch in := e.Inputs; e.Decision {
	case "confirmed":
		return text(say.Format(l, "%s confirmed", dir), say.Format(l, "20-bar %s on %.1fx volume", ext, *in.VolumeRatio))
	case "pullback":
		return text(say.Format(l, "%s intact", dir), say.Format(l, "pullback held the supertrend line %s", price(*in.Supertrend)))
	case "reversal":
		what := say.Format(l, "%s again", dir)
		if in.Judged.Signal == w.Triggers[0].Signal {
			what = say.Format(l, "%s reversal", opp)
		}
		kind := "flip"
		if in.Judged.Kind == "volume-impulse" {
			kind = "impulse"
		}
		return text(what, say.Format(l, "%s %s %s of %s UTC invalidated, %.2f ATR beyond %s", in.Judged.Granularity,
			catalogueWord(l, in.Judged.Signal), catalogueWord(l, kind), in.Judged.BarTime.UTC().Format("15:04"),
			math.Abs(e.Close-*in.Line) / *in.ATR, price(*in.Line)))
	case "exhausted":
		return text(say.Format(l, "%s exhausted", dir), say.Format(l, "two quiet inside bars, RSI %.1f", *in.RSI))
	}
	return ""
}
