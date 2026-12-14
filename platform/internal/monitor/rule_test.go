package monitor

import (
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

func TestRuleMonitorParity(t *testing.T) {
	bars := make([]indicator.Candle, 15)
	for i := range bars {
		bars[i] = indicator.Candle{Time: time.Unix(int64(i*300), 0).UTC().Format(time.RFC3339), Close: 100, High: 101, Low: 99}
	}
	for _, tc := range []struct {
		kind, dir string
		level     float64
	}{
		{"close_beyond", "above", 99}, {"close_beyond", "below", 101},
		{"close_beyond", "above", 100}, {"close_beyond", "below", 100},
		{"price_cross", "up", 101}, {"price_cross", "down", 99},
		{"price_cross", "up", 100}, {"price_cross", "down", 100},
		{"price_cross", "up", 102}, {"price_cross", "down", 98},
	} {
		p := long()
		p.LastClose = bars[13].Close
		p.Plan.Tripwires = []domain.Tripwire{{Kind: tc.kind, Dir: tc.dir, Level: tc.level}}
		want := len(Step(p, bar(100, 101, 99, 100), Env{}).Fired) == 1
		r := domain.Rule{
			Version: domain.RuleVersion, Instrument: "WTI", Timeframe: "M5", Mode: "once", ExpiresAt: time.Unix(10000, 0),
			Conditions: []domain.Condition{{Kind: tc.kind, Dir: tc.dir, Level: tc.level}},
		}
		got := r.Evaluate(bars, 14, indicator.Summary(bars), nil, nil)
		if got.Reason != "" || got.Fired != want {
			t.Errorf("%v: got %+v, monitor fired %v", tc, got, want)
		}
	}
}
