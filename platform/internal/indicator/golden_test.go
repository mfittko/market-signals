package indicator

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/golden"
)

const goldenFile = "../../../test/golden/indicators.json"

// sliceA lists the recorded keys this package computes; the Supertrend, ADX and resample keys are not ported here.
var sliceA = []string{"atr14", "rsi14", "ema20", "macd", "bollinger", "vwap", "volumeRatio20"}

type indicatorsCase struct {
	name   string
	series string
	want   json.RawMessage
}

// loadIndicators returns the series of indicators.json and its indicators cases, each expected value cut to sliceA.
func loadIndicators(t *testing.T) (map[string][]Candle, []indicatorsCase) {
	t.Helper()
	data, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	f, err := golden.Decode(data, "indicators")
	if err != nil {
		t.Fatal(err)
	}
	var s struct{ Series map[string][]Candle }
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	var cases []indicatorsCase
	for _, c := range f.Cases {
		var in struct{ Kind, Series string }
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(err)
		}
		if in.Kind != "indicators" {
			continue
		}
		var exp map[string]json.RawMessage
		if err := json.Unmarshal(c.Expected, &exp); err != nil {
			t.Fatal(err)
		}
		want := map[string]json.RawMessage{}
		for _, k := range sliceA {
			v, ok := exp[k]
			if !ok {
				t.Fatalf("%s: no recorded %s", c.Name, k)
			}
			want[k] = v
		}
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, indicatorsCase{c.Name, in.Series, raw})
	}
	return s.Series, cases
}

// nullable writes an empty slot (NaN) as null, like the recorded file.
func nullable(xs []float64) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		if !math.IsNaN(x) {
			out[i] = x
		}
	}
	return out
}

// result builds the recorded shape of the slice A keys.
func result(candles []Candle, emaPeriod int) map[string]any {
	closes := make([]float64, len(candles))
	for i, c := range candles {
		closes[i] = c.Close
	}
	m := MACD(closes)
	b := Bollinger(closes)
	var vr any
	if v, ok := VolumeRatio(candles, 20); ok {
		vr = v
	}
	return map[string]any{
		"atr14":         nullable(ATR(candles, 14)),
		"rsi14":         nullable(RSI(closes, 14)),
		"ema20":         nullable(EMA(closes, emaPeriod)),
		"macd":          map[string]any{"line": nullable(m.Line), "signal": nullable(m.Signal), "hist": nullable(m.Hist)},
		"bollinger":     map[string]any{"mid": nullable(b.Mid), "upper": nullable(b.Upper), "lower": nullable(b.Lower), "width": nullable(b.Width)},
		"vwap":          nullable(VWAP(candles)),
		"volumeRatio20": vr,
	}
}

func TestGoldenIndicators(t *testing.T) {
	series, cases := loadIndicators(t)
	replayed := map[string]bool{}
	for _, c := range cases {
		candles, ok := series[c.series]
		if !ok {
			t.Fatalf("%s: unknown series %q", c.name, c.series)
		}
		if err := golden.Match(result(candles, 20), c.want); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		replayed[c.series] = true
	}
	for _, s := range []string{"walk100", "flat40", "short5"} {
		if !replayed[s] {
			t.Errorf("no indicators case replays %s", s)
		}
	}
}
