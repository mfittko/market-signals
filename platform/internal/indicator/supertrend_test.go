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
		got["supertrend"], got["flips"] = supertrendKeys(series[c.series], 2)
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
		bar("not a time", 500, 50, false),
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
	for g, want := range map[string]int64{"M15": 900000, "H4": 14400000, "M": 300000, "D1": 300000, "M-5": 300000} {
		if got := granularityMs(g); got != want {
			t.Errorf("granularityMs(%q) = %d, want %d", g, got, want)
		}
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

func TestToFixed4RoundsExactTiesAwayFromZero(t *testing.T) {
	if got := toFixed4(0.03125); got != 0.0313 {
		t.Errorf("0.03125: got %v", got)
	}
	if got := toFixed4(-0.03125); got != -0.0313 {
		t.Errorf("-0.03125: got %v", got)
	}
	for k := 0; k <= 200000; k++ {
		v := float64(k) / 100000
		scaled := new(big.Rat).Mul(new(big.Rat).SetFloat64(v), big.NewRat(10000, 1))
		if !scaled.IsInt() && new(big.Rat).Add(scaled, scaled).IsInt() {
			continue // an exact binary tie, where FormatFloat rounds to even
		}
		want, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 4, 64), 64)
		if got := toFixed4(v); got != want {
			t.Fatalf("%v: got %v, want %v", v, got, want)
		}
	}
}
