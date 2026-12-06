package indicator

import (
	"math"
	"testing"
)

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
