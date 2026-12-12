package indicator

import "testing"

// The golden walk100 rate is 100, so this pins the rounding the golden cases do not reach.
func TestWinRateRoundsLikeTheEngine(t *testing.T) {
	flips := []Flip{
		{Index: 0, Signal: "buy", Price: 100},       // exits at 100.0004: +0.0004 % rounds to 0.000, not a win
		{Index: 1, Signal: "sell", Price: 100.0004}, // exits at 99: a win
		{Index: 2, Signal: "sell", Price: 99},       // exits at 101: a loss
		{Index: 3, Signal: "buy", Price: 101},       // open: does not count
	}
	if r := WinRate(flips); r == nil || *r != 33.3 {
		t.Fatalf("win rate %v, want 33.3", r)
	}
	if r := WinRate(flips[:1]); r != nil {
		t.Fatalf("one open trade: win rate %v, want nil", *r)
	}
	if r := WinRate(nil); r != nil {
		t.Fatalf("no flips: win rate %v, want nil", *r)
	}
}
