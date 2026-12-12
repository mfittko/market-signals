package indicator

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/golden"
)

const goldenFile = "../../../test/golden/indicators.json"

// replayedKeys lists the recorded keys this package computes.
var replayedKeys = []string{"atr14", "rsi14", "ema20", "macd", "bollinger", "vwap", "volumeRatio20",
	"supertrend", "flips", "winRatePct", "adx14", "resampleM15", "htfM15"}

type indicatorsCase struct {
	name   string
	series string
	want   json.RawMessage
	flip   string // axis-snapshot input; "" is no flip
}

// loadIndicators returns the series of indicators.json and its indicators cases, each expected value cut to replayedKeys.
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
		for _, k := range replayedKeys {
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
		cases = append(cases, indicatorsCase{c.Name, in.Series, raw, ""})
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

// supertrendKeys builds the recorded supertrend, flips and win rate: an error is {error} with null flips and a
// null win rate, a warm-up bar null.
func supertrendKeys(candles []Candle, mult float64) (st, flips, winRate any) {
	bars, err := Supertrend(candles, 10, mult)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil, nil
	}
	out := make([]any, len(bars))
	for i, b := range bars {
		if b.Valid {
			out[i] = map[string]any{"trend": b.Trend, "supertrend": b.Value, "atr": b.ATR}
		}
	}
	fl := Flips(candles, bars)
	if r := WinRate(fl); r != nil {
		winRate = *r
	}
	return out, fl, winRate
}

// result builds the recorded shape of the replayed keys.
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
	st, flips, winRate := supertrendKeys(candles, 3)
	buckets := []any{}
	for _, b := range Resample(candles, "M5", "M15") {
		buckets = append(buckets, map[string]any{"time": b.Time, "open": b.Open, "high": b.High, "low": b.Low,
			"close": b.Close, "volume": b.Volume, "complete": !b.Forming})
	}
	return map[string]any{
		"supertrend":    st,
		"flips":         flips,
		"winRatePct":    winRate,
		"adx14":         nullable(ADX(candles, 14)),
		"resampleM15":   buckets,
		"htfM15":        HTF(candles, "M5", "M15", 10, 3),
		"atr14":         nullable(ATR(candles, 14)),
		"rsi14":         nullable(RSI(closes, 14)),
		"ema20":         nullable(EMA(closes, emaPeriod)),
		"macd":          map[string]any{"line": nullable(m.Line), "signal": nullable(m.Signal), "hist": nullable(m.Hist)},
		"bollinger":     map[string]any{"mid": nullable(b.Mid), "upper": nullable(b.Upper), "lower": nullable(b.Lower), "width": nullable(b.Width)},
		"vwap":          nullable(VWAP(candles)),
		"volumeRatio20": vr,
	}
}

// loadCases returns the series of indicators.json, a bar with complete false marked Forming, and its cases of one kind.
func loadCases(t *testing.T, kind string) (map[string][]Candle, []indicatorsCase) {
	t.Helper()
	data, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	f, err := golden.Decode(data, "indicators")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Series map[string][]struct {
			Candle
			Complete *bool `json:"complete"`
		}
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	series := map[string][]Candle{}
	for name, bars := range s.Series {
		for _, b := range bars {
			b.Candle.Forming = b.Complete != nil && !*b.Complete
			series[name] = append(series[name], b.Candle)
		}
	}
	var cases []indicatorsCase
	for _, c := range f.Cases {
		var in struct{ Kind, Series, Flip string }
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(err)
		}
		if in.Kind == kind {
			cases = append(cases, indicatorsCase{c.Name, in.Series, c.Expected, in.Flip})
		}
	}
	return series, cases
}

// replayKind matches every case of kind against run and fails unless exactly want cases replay,
// so a dropped case cannot leave its branch unchecked.
func replayKind(t *testing.T, kind string, want int, run func(candles []Candle, c indicatorsCase) any) {
	t.Helper()
	series, cases := loadCases(t, kind)
	for _, c := range cases {
		candles, ok := series[c.series]
		if !ok {
			t.Fatalf("%s: unknown series %q", c.name, c.series)
		}
		if err := golden.Match(run(candles, c), c.want); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if len(cases) != want {
		t.Errorf("%s: replayed %d cases, want %d", kind, len(cases), want)
	}
}

func TestGoldenAxisSnapshot(t *testing.T) {
	replayKind(t, "axis-snapshot", 5, func(candles []Candle, c indicatorsCase) any {
		return AxisSnapshot(candles, "SYNTH/USD", "M5", c.flip)
	})
}

func TestGoldenImpulses(t *testing.T) {
	replayKind(t, "impulses", 2, func(candles []Candle, _ indicatorsCase) any {
		return Impulses(candles, 2, 20, 10)
	})
}

func TestGoldenQuote(t *testing.T) {
	replayKind(t, "quote", 3, func(candles []Candle, _ indicatorsCase) any { return Quote(candles) })
}

func TestGoldenSupertrendSeries(t *testing.T) {
	replayKind(t, "st-series", 3, func(candles []Candle, _ indicatorsCase) any { return SupertrendSeries(candles) })
}

func TestGoldenSummary(t *testing.T) {
	series, cases := loadCases(t, "summary")
	replayed := map[string]bool{}
	for _, c := range cases {
		candles, ok := series[c.series]
		if !ok {
			t.Fatalf("%s: unknown series %q", c.name, c.series)
		}
		if err := golden.Match(Summary(candles), c.want); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		replayed[c.series] = true
	}
	// A dropped case would leave its branch unchecked; an extra one has no reviewed branch.
	want := []string{"walk240", "walk100", "flat40", "short5", "cross20"}
	for _, s := range want {
		if !replayed[s] {
			t.Errorf("no summary case replays %s", s)
		}
	}
	if len(replayed) != len(want) {
		t.Errorf("summary cases replay %v, want exactly %v", replayed, want)
	}
}

// TestSummaryThresholds pins the bar counts where the summary, its EMA50 and its EMA200 start.
func TestSummaryThresholds(t *testing.T) {
	series, _ := loadCases(t, "summary")
	walk := series["walk100"]
	if Summary(walk[:14]) != nil {
		t.Error("14 bars: want nil summary")
	}
	if Summary(walk[:15]) == nil {
		t.Error("15 bars: want a summary")
	}
	if s := Summary(walk[:49]); s == nil || s.EMA.EMA50 != nil {
		t.Errorf("49 bars: want a summary with nil EMA50, got %+v", s)
	}
	if s := Summary(walk[:50]); s == nil || s.EMA.EMA50 == nil {
		t.Errorf("50 bars: want a summary with EMA50, got %+v", s)
	}
	long := series["walk240"]
	if s := Summary(long[:199]); s == nil || s.EMA.EMA200 != nil {
		t.Errorf("199 bars: want a summary with nil EMA200, got %+v", s)
	}
	if s := Summary(long[:200]); s == nil || s.EMA.EMA200 == nil {
		t.Errorf("200 bars: want a summary with EMA200, got %+v", s)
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
