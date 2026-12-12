package indicator

import (
	"math"
	"math/big"
	"strconv"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/golden"
)

func TestGoldenReplayFailsOnAWrongSupertrend(t *testing.T) {
	series, cases := loadIndicators(t)
	for _, c := range cases {
		if c.series != "walk100" {
			continue
		}
		got := result(series[c.series], 20)
		got["supertrend"], got["flips"], _ = supertrendKeys(series[c.series], 2)
		if golden.Match(got, c.want) == nil {
			t.Error("a supertrend with multiplier 2 matched")
		}
		return
	}
	t.Fatal("no walk100 case")
}

func bar(time string, price, volume float64, forming bool) Candle {
	return Candle{Time: time, Open: price, High: price + 1, Low: price - 1, Close: price, Volume: volume, Forming: forming}
}

func TestResampleSkipsFormingBarsAndFlagsTheTrailingBucketByTheLastCompletedBar(t *testing.T) {
	got := Resample([]Candle{
		bar("2026-01-05T00:00:00Z", 10, 1, false),
		bar("2026-01-05T00:05:00Z", 12, 2, false),
		bar("2026-01-05T00:10:00Z", 11, 3, false),
		bar("2026-01-05T00:15:00Z", 20, 4, false),
		bar("not a time", 500, 50, false), // deliberate divergence: Node throws on an unparseable time, Go skips the bar
		bar("2026-01-05T00:20:00Z", 21, 5, false),
		bar("2026-01-05T00:25:00Z", 999, 100, true),
	}, "M5", "M15")
	want := []Candle{
		{Time: "2026-01-05T00:00:00.000Z", Open: 10, High: 13, Low: 9, Close: 11, Volume: 6},
		// the last completed bar ends at 00:25, before the bucket ends at 00:30; the forming 00:25 bar does not count
		{Time: "2026-01-05T00:15:00.000Z", Open: 20, High: 22, Low: 19, Close: 21, Volume: 9, Forming: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d buckets %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("bucket %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestResampleUnknownGranularityMeansFiveMinutes(t *testing.T) {
	got := Resample([]Candle{
		bar("2026-01-05T00:00:00Z", 10, 1, false),
		bar("2026-01-05T00:05:00Z", 11, 1, false),
		bar("2026-01-05T00:10:00Z", 12, 1, false),
	}, "bogus", "M+15")
	if len(got) != 3 || got[1].Time != "2026-01-05T00:05:00.000Z" || got[2].Forming {
		t.Fatalf("got %+v, want three complete 5-minute buckets", got)
	}
	for g, want := range map[string]int64{"M15": 900000, "H4": 14400000, "M": 300000, "D1": 300000, "M-5": 300000,
		"M0": 0, "H9223372036854775807": 0, "M99999999999999999999": 0} {
		if got := granularityMs(g); got != want {
			t.Errorf("granularityMs(%q) = %d, want %d", g, got, want)
		}
	}
}

func TestResampleToAZeroDurationIsNil(t *testing.T) {
	if got := Resample([]Candle{bar("2026-01-05T00:00:00Z", 10, 1, false)}, "M5", "M0"); got != nil {
		t.Fatalf("got %+v, want nil", got)
	}
}

func TestResampleWithNoCompletedBarIsEmpty(t *testing.T) {
	got := Resample([]Candle{bar("2026-01-05T00:00:00Z", 10, 1, true)}, "M5", "M15")
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want an empty non-nil slice", got)
	}
}

func TestResampleUnsortedInputFlagsTheTrailingBucketByTheLastCompletedBarInInputOrder(t *testing.T) {
	// the latest bar ends at 00:15 and would complete the bucket; the last bar in input order ends at 00:10
	got := Resample([]Candle{
		bar("2026-01-05T00:10:00Z", 12, 1, false),
		bar("2026-01-05T00:00:00Z", 10, 2, false),
		bar("2026-01-05T00:05:00Z", 11, 3, false),
	}, "M5", "M15")
	want := Candle{Time: "2026-01-05T00:00:00.000Z", Open: 12, High: 13, Low: 9, Close: 11, Volume: 6, Forming: true}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %+v, want [%+v]", got, want)
	}
}

func TestSupertrendNeedsPeriodPlusTwoBars(t *testing.T) {
	candles := make([]Candle, 5)
	for i := range candles {
		candles[i] = bar("2026-01-05T00:00:00Z", 10, 1, false)
	}
	if _, err := Supertrend(candles[:4], 3, 3); err == nil || err.Error() != "need at least 5 candles, got 4" {
		t.Errorf("4 bars: got %v", err)
	}
	if bars, err := Supertrend(candles, 3, 3); err != nil || len(bars) != 5 {
		t.Errorf("5 bars: got %v, %v", bars, err)
	}
}

func TestSupertrendTiesAtABandKeepTheTrendAndTheBand(t *testing.T) {
	// The range is always 2 and each bar's range holds the previous close, so the ATR is exactly 2;
	// with multiplier 0.5 the basic bands are the bar's high and low.
	hlc := [][3]float64{{12, 10, 11}, {12, 10, 11}, {12, 10, 11}, {12, 10, 10}, {11, 9, 10}, {10, 8, 8}, {10, 8, 10}, {11, 9, 9}}
	candles := make([]Candle, len(hlc))
	for i, p := range hlc {
		candles[i] = Candle{Time: "2026-01-05T00:00:00Z", High: p[0], Low: p[1], Close: p[2]}
	}
	want := []struct {
		trend string
		value float64
	}{
		2: {"up", 10},
		3: {"up", 10},
		4: {"up", 10},   // prevClose 10 equals the lower band 10: the band stays 10, a reset gives 9
		5: {"down", 10}, // close 8 is below the lower band 10
		6: {"down", 10}, // close 10 equals the upper band 10: the trend stays down
		7: {"down", 10}, // prevClose 10 equals the upper band 10: the band stays 10, a reset gives 11
	}
	bars, err := Supertrend(candles, 2, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i < len(want); i++ {
		b := bars[i]
		if !b.Valid || b.ATR != 2 || b.Trend != want[i].trend || b.Value != want[i].value {
			t.Errorf("bar %d: got %+v, want %s %v with ATR 2", i, b, want[i].trend, want[i].value)
		}
	}
	if bars[0].Valid || bars[1].Valid {
		t.Errorf("warm-up bars are valid: %+v", bars[:2])
	}
}

func TestADXIsEmptyUpToTwicePeriodBars(t *testing.T) {
	candles := make([]Candle, 29)
	for i := range candles {
		candles[i] = bar("2026-01-05T00:00:00Z", 10+float64(i%5), 1, false)
	}
	if out := ADX(candles[:28], 14); len(out) != 28 || !allNaN(out) {
		t.Errorf("28 bars: got %v, want all NaN", out)
	}
	if out := ADX(candles, 14); math.IsNaN(out[28]) || !allNaN(out[:28]) {
		t.Errorf("29 bars: got %v, want only the last slot set", out)
	}
}

func TestADXCountsARangeWithNoDirectionalMovementAsZeroDX(t *testing.T) {
	candles := make([]Candle, 29)
	for i := range candles {
		candles[i] = Candle{Time: "2026-01-05T00:00:00Z", High: 11, Low: 9, Close: 10}
	}
	if out := ADX(candles, 14); out[28] != 0 {
		t.Errorf("got %v, want 0", out[28])
	}
}

// precisions are the decimals the summary and HTF round to.
var precisions = []int{1, 2, 3, 4, 5}

func TestToFixedReturnsNonFiniteValuesUnchanged(t *testing.T) {
	for _, d := range precisions {
		if got := ToFixed(math.NaN(), d); !math.IsNaN(got) {
			t.Errorf("d=%d NaN: got %v", d, got)
		}
		for _, v := range []float64{math.Inf(1), math.Inf(-1)} {
			if got := ToFixed(v, d); got != v {
				t.Errorf("d=%d %v: got %v", d, v, got)
			}
		}
	}
}

func TestToFixedRoundsExactTiesAwayFromZero(t *testing.T) {
	// Each tie is exact in binary: FormatFloat would round it to even.
	ties := map[int][2]float64{1: {0.25, 0.3}, 2: {0.125, 0.13}, 3: {0.0625, 0.063}, 4: {0.03125, 0.0313}, 5: {0.015625, 0.01563}}
	for _, d := range precisions {
		tie := ties[d]
		if got := ToFixed(tie[0], d); got != tie[1] {
			t.Errorf("d=%d %v: got %v, want %v", d, tie[0], got, tie[1])
		}
		if got := ToFixed(-tie[0], d); got != -tie[1] {
			t.Errorf("d=%d %v: got %v, want %v", d, -tie[0], got, -tie[1])
		}
		if got := ToFixed(math.Copysign(0, -1), d); math.Signbit(got) {
			t.Errorf("d=%d -0: got %v, want +0", d, got)
		}
		scale := new(big.Rat).SetFrac(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(d)), nil), big.NewInt(1))
		for k := 0; k <= 200000; k++ {
			v := float64(k) / math.Pow10(d+1) // one digit past d, so each d gets values near its half-unit
			scaled := new(big.Rat).Mul(new(big.Rat).SetFloat64(v), scale)
			if !scaled.IsInt() && new(big.Rat).Add(scaled, scaled).IsInt() {
				continue // an exact binary tie, checked above
			}
			want, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', d, 64), 64)
			if got := ToFixed(v, d); got != want {
				t.Fatalf("d=%d %v: got %v, want %v", d, v, got, want)
			}
		}
	}
}
