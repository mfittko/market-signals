package indicator

import (
	"encoding/json"
	"math"
	"testing"
)

// TestAxisSnapshotSkipsFormingBar pins the completed-bars filter: a forming tail changes nothing.
func TestAxisSnapshotSkipsFormingBar(t *testing.T) {
	series, _ := loadCases(t, "axis-snapshot")
	walk := series["walk100"]
	last := walk[len(walk)-1]
	forming := Candle{Time: "2099-01-01T00:00:00.000Z", Open: last.Close, High: last.Close * 2, Low: last.Close / 2,
		Close: last.Close * 1.5, Volume: last.Volume * 10, Forming: true}
	withTail := append(append([]Candle{}, walk...), forming)
	want, err := json.Marshal(AxisSnapshot(walk, "SYNTH/USD", "M5", "buy"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(AxisSnapshot(withTail, "SYNTH/USD", "M5", "buy"))
	if err != nil {
		t.Fatal(err)
	}
	if string(want) == "null" || string(got) != string(want) {
		t.Errorf("with a forming bar: %s, want %s", got, want)
	}
}

// TestImpulsesZeroVolumeWindow pins the zero-average guard: no impulse, and an empty, non-nil result.
func TestImpulsesZeroVolumeWindow(t *testing.T) {
	bars := make([]Candle, 22)
	for i := range bars {
		bars[i] = Candle{Time: "2026-01-05T00:00:00.000Z", Open: 80, High: 81, Low: 79, Close: 80}
	}
	bars[20].Close, bars[21].Close = 80.5, 80.8
	got := Impulses(bars, 2, 20, 10)
	if got == nil || len(got) != 0 {
		t.Errorf("zero-volume window: %+v, want an empty non-nil result", got)
	}
	if _, err := json.Marshal(got); err != nil {
		t.Error(err)
	}
}

// TestImpulsesMaxCooldown pins Node's -Infinity start: the first impulse fires whatever the cooldown.
func TestImpulsesMaxCooldown(t *testing.T) {
	series, _ := loadCases(t, "impulses")
	got := Impulses(series["impulse60"], 2, 20, math.MaxInt)
	want := Impulse{Time: "2026-01-05T02:35:00.000Z", Direction: "up", VolRatio: 9.85, Price: 81.31}
	if len(got) != 1 || got[0] != want {
		t.Errorf("cooldown MaxInt: %+v, want [%+v]", got, want)
	}
}

func TestQuoteNoBars(t *testing.T) {
	if q := Quote(nil); q != nil {
		t.Errorf("Quote(nil) = %+v, want nil", q)
	}
}

// TestJSRound pins Math.round semantics: a half rounds toward +Infinity and the binary value decides.
func TestJSRound(t *testing.T) {
	for _, c := range []struct {
		v    float64
		p    int
		want float64
	}{
		{2.5, 0, 3},
		{-2.5, 0, -2},
		{1.005, 2, 1},
		{0.49999999999999994, 0, 0},
	} {
		if got := jsRound(c.v, c.p); got == nil || *got != c.want {
			t.Errorf("jsRound(%v, %d) = %v, want %v", c.v, c.p, got, c.want)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := jsRound(v, 2); got != nil {
			t.Errorf("jsRound(%v, 2) = %v, want nil", v, *got)
		}
	}
}
