package indicator

import (
	"math"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/golden"
)

func TestGoldenReplayFailsOnAMissingOrWrongKey(t *testing.T) {
	series, cases := loadIndicators(t)
	for _, c := range cases {
		if c.series != "walk100" {
			continue
		}
		got := result(series[c.series], 20)
		delete(got, "vwap")
		if golden.Match(got, c.want) == nil {
			t.Error("a result without vwap matched")
		}
		if golden.Match(result(series[c.series], 21), c.want) == nil {
			t.Error("an ema with period 21 matched ema20")
		}
		return
	}
	t.Fatal("no walk100 case")
}

func closesOf(xs ...float64) []Candle {
	out := make([]Candle, len(xs))
	for i, x := range xs {
		out[i] = Candle{Time: "2026-01-05T00:00:00.000Z", Open: x, High: x, Low: x, Close: x, Volume: 100}
	}
	return out
}

func allNaN(xs []float64) bool {
	for _, x := range xs {
		if !math.IsNaN(x) {
			return false
		}
	}
	return true
}

func TestRSIAndATRNeedMoreThanPeriodBars(t *testing.T) {
	closes := make([]float64, 14)
	for i := range closes {
		closes[i] = float64(100 + i)
	}
	if r := RSI(closes, 14); len(r) != 14 || !allNaN(r) {
		t.Errorf("rsi with 14 bars: %v", r)
	}
	if a := ATR(closesOf(closes...), 14); len(a) != 14 || !allNaN(a) {
		t.Errorf("atr with 14 bars: %v", a)
	}
}

func TestRSIOnARisingSeriesIs100(t *testing.T) {
	closes := make([]float64, 20)
	for i := range closes {
		closes[i] = float64(100 + i)
	}
	r := RSI(closes, 14)
	if !allNaN(r[:14]) {
		t.Errorf("warm-up slots: %v", r[:14])
	}
	for i := 14; i < len(r); i++ {
		if r[i] != 100 {
			t.Errorf("rsi[%d] = %v, want 100", i, r[i])
		}
	}
}

func TestVWAPResetsOnTheDateAndHoldsTheTypicalPriceWithoutVolume(t *testing.T) {
	bar := func(time string, h, l, c, v float64) Candle {
		return Candle{Time: time, Open: c, High: h, Low: l, Close: c, Volume: v}
	}
	got := VWAP([]Candle{
		bar("2026-01-05T23:50:00.000Z", 12, 9, 9, 0),    // typical 10, no volume yet
		bar("2026-01-05T23:55:00.000Z", 21, 18, 21, 5),  // typical 20
		bar("2026-01-05T23:58:00.000Z", 42, 39, 39, 15), // typical 40, same date: (20*5+40*15)/20
		bar("2026-01-06T00:00:00.000Z", 33, 27, 30, 0),  // new date, no volume: typical 30
		bar("2026-01-06T00:05:00.000Z", 42, 39, 39, 5),  // typical 40, only this day counts
	})
	for i, want := range []float64{10, 20, 35, 30, 40} {
		if !golden.Close(got[i], want) {
			t.Errorf("vwap[%d] = %v, want %v", i, got[i], want)
		}
	}
}

func TestEMAAndMACDOnAnEmptySeriesAreEmpty(t *testing.T) {
	if e := EMA(nil, 20); len(e) != 0 {
		t.Errorf("ema of nothing: %v", e)
	}
	if m := MACD(nil); len(m.Line) != 0 || len(m.Signal) != 0 || len(m.Hist) != 0 {
		t.Errorf("macd of nothing: %+v", m)
	}
}

func TestVWAPOnAShortTimeHoldsTheTypicalPrice(t *testing.T) {
	got := VWAP([]Candle{
		{Time: "", High: 2, Low: 1, Close: 1.5, Volume: 1},
		{Time: "2026", High: 4, Low: 2, Close: 3, Volume: 0}, // new prefix resets, no volume: typical 3
	})
	for i, want := range []float64{1.5, 3} {
		if !golden.Close(got[i], want) {
			t.Errorf("vwap[%d] = %v, want %v", i, got[i], want)
		}
	}
}

func TestVolumeRatioNeedsAFullWindowAndAPositiveMean(t *testing.T) {
	if _, ok := VolumeRatio(closesOf(make([]float64, 20)...), 20); ok {
		t.Error("20 bars gave a ratio for period 20")
	}
	c := closesOf(make([]float64, 21)...)
	for i := range c {
		c[i].Volume = 0
	}
	c[20].Volume = 50
	if _, ok := VolumeRatio(c, 20); ok {
		t.Error("a zero mean gave a ratio")
	}
}

func TestBollingerWidthIsEmptyAtAZeroMid(t *testing.T) {
	// mean exactly 0 with sd 1, so an unguarded width would be +Inf
	closes := make([]float64, 20)
	for i := range closes {
		closes[i] = float64(2*(i%2) - 1)
	}
	b := Bollinger(closes)
	if b.Mid[19] != 0 || b.Upper[19] != 2 || b.Lower[19] != -2 || !math.IsNaN(b.Width[19]) {
		t.Errorf("mid %v upper %v lower %v width %v", b.Mid[19], b.Upper[19], b.Lower[19], b.Width[19])
	}
	if !math.IsNaN(b.Mid[18]) {
		t.Errorf("mid[18] = %v, want empty", b.Mid[18])
	}
}
