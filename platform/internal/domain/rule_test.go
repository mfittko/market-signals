package domain

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
)

func ruleCandles(t *testing.T, name string) []indicator.Candle {
	t.Helper()
	data, err := os.ReadFile("../../../test/golden/indicators.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Series map[string][]struct {
			indicator.Candle
			Complete bool
			Partial  bool
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	var bars []indicator.Candle
	for _, bar := range fixture.Series[name] {
		bar.Forming = !bar.Complete || bar.Partial
		bars = append(bars, bar.Candle)
	}
	return bars
}

func TestRuleInputs(t *testing.T) {
	bars := ruleCandles(t, "walk240")
	s := indicator.Summary(bars)
	st, err := indicator.Supertrend(bars, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	flips := indicator.Flips(bars, st)
	impulses := indicator.Impulses(ruleCandles(t, "impulse60"), 2, 20, 10)
	if s == nil || s.EMA.EMA50 == nil || s.EMA.EMA200 == nil || s.Extremes.HighATR == nil ||
		s.Volume.Ratio20 == nil || len(flips) == 0 || len(impulses) == 0 {
		t.Fatalf("missing inputs: %+v %v %v", s, flips, impulses)
	}
	for _, e := range flips {
		r := ruleFor(Condition{Kind: "fresh_flip", Filter: e.Signal})
		if !r.Evaluate(bars, e.Index, nil, flips, nil).Fired {
			t.Fatal(e)
		}
	}
	series := ruleCandles(t, "impulse60")
	for _, e := range impulses {
		i := slices.IndexFunc(series, func(b indicator.Candle) bool { return b.Time == e.Time })
		filter := map[string]string{"up": "buy", "down": "sell"}[e.Direction]
		if !ruleFor(Condition{Kind: "impulse", Filter: filter}).Evaluate(series, i, nil, nil, impulses).Fired {
			t.Fatal(e)
		}
	}
}

func ruleFor(cs ...Condition) Rule {
	return Rule{Version: RuleVersion, Instrument: "WTI", Timeframe: "M5", Conditions: cs, ExpiresAt: time.Unix(1, 0), Mode: "once"}
}

func TestRuleCheck(t *testing.T) {
	if RuleVersion != 1 {
		t.Fatal(RuleVersion)
	}
	for n := 0; n <= 5; n++ {
		r := ruleFor()
		for range n {
			r.Conditions = append(r.Conditions, Condition{Kind: "impulse"})
		}
		if err := r.Check(); (err == nil) != (n >= 1 && n <= 4) || err != nil && !strings.Contains(err.Error(), "conditions") {
			t.Errorf("%d conditions: %v", n, err)
		}
	}
	for field, change := range map[string]func(*Rule){
		"version":      func(r *Rule) { r.Version++ },
		"instrument":   func(r *Rule) { r.Instrument = "WTI!" },
		"timeframe":    func(r *Rule) { r.Timeframe = "M05" },
		"expiresAt":    func(r *Rule) { r.ExpiresAt = time.Time{} },
		"cooldownBars": func(r *Rule) { r.CooldownBars = -1 },
		"mode":         func(r *Rule) { r.Mode = "forever" },
	} {
		r := ruleFor(Condition{Kind: "impulse"})
		change(&r)
		if err := r.Check(); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: %v", field, err)
		}
	}
	for _, kind := range []string{"adverse_pct", "adverse_atr", "no_progress", "opposite_flip", "feed_stale", "unknown"} {
		scope := "position"
		if kind == "feed_stale" {
			scope = "operational"
		} else if kind == "unknown" {
			scope = ""
		}
		err := ruleFor(Condition{Kind: kind}).Check()
		if ConditionKind(kind).Scope != scope || err == nil || !strings.Contains(err.Error(), "conditions[0].kind") {
			t.Errorf("%s: %v", kind, err)
		}
	}
	for _, tc := range []struct {
		field string
		c     Condition
	}{
		{"dir", Condition{Kind: "close_beyond", Level: 1, Dir: "up"}},
		{"dir", Condition{Kind: "price_cross", Level: 1, Dir: "above"}},
		{"dir", Condition{Kind: "rsi", Dir: "below"}},
		{"level", Condition{Kind: "price_cross", Level: math.Inf(1), Dir: "up"}},
		{"level", Condition{Kind: "atr_distance", Reference: "level", Comparator: ">="}},
		{"level", Condition{Kind: "impulse", Level: 5}},
		{"reference", Condition{Kind: "atr_distance", Reference: "ema200"}},
		{"reference", Condition{Kind: "ema_position", Reference: "vwap", Dir: "above"}},
		{"reference", Condition{Kind: "extreme_distance", Reference: "close"}},
		{"reference", Condition{Kind: "vwap_distance", Reference: "ema20"}},
		{"comparator", Condition{Kind: "volume_ratio", Comparator: "<="}},
		{"comparator", Condition{Kind: "rsi", Comparator: ">"}},
		{"comparator", Condition{Kind: "fresh_flip", Comparator: "<="}},
		{"threshold", Condition{Kind: "impulse", Threshold: 1}},
		{"threshold", Condition{Kind: "rsi", Comparator: ">=", Threshold: 101}},
		{"threshold", Condition{Kind: "rsi", Comparator: "<=", Threshold: -1}},
		{"threshold", Condition{Kind: "volume_ratio", Threshold: -1}},
		{"threshold", Condition{Kind: "extreme_distance", Reference: "high", Threshold: -1}},
		{"threshold", Condition{Kind: "vwap_distance", Comparator: "<=", Threshold: math.NaN()}},
		{"threshold", Condition{Kind: "atr_distance", Reference: "vwap", Comparator: "<=", Threshold: math.Inf(-1)}},
		{"filter", Condition{Kind: "impulse", Filter: "up"}},
		{"filter", Condition{Kind: "fresh_flip", Filter: "down"}},
		{"filter", Condition{Kind: "news_escalation", Filter: "buy"}},
	} {
		if err := ruleFor(Condition{Kind: "impulse"}, tc.c).Check(); err == nil || !strings.Contains(err.Error(), "conditions[1]."+tc.field) {
			t.Errorf("%+v: want %s, got %v", tc.c, tc.field, err)
		}
	}
}

func TestSharedConditions(t *testing.T) {
	for _, kind := range strings.Fields("close_beyond price_cross volume_ratio rsi atr_distance vwap_distance ema_position extreme_distance fresh_flip impulse news_escalation") {
		info := ConditionKind(kind)
		price := kind == "price_cross" || kind == "close_beyond"
		shared := price || kind == "impulse" || kind == "news_escalation"
		if info.Scope != "market" || info.PriceOnly != price || info.Tripwire != shared || info.Disabled != (kind == "news_escalation") {
			t.Errorf("%s: %+v", kind, info)
		}
		for _, d := range []string{"", "up", "down", "above", "below"} {
			for _, level := range []float64{-1, 0, 1, math.NaN(), math.Inf(1)} {
				tw := Tripwire{Kind: kind, Level: level, Dir: d}
				c := Condition{Kind: kind}
				if price {
					c.Level, c.Dir = level, d
				}
				if (tw.Check() == nil) != (shared && ruleFor(c).Check() == nil) {
					t.Errorf("tripwire mismatch %+v", tw)
				}
			}
		}
	}
}

var waiting = RuleResult{Reason: "waiting for data"}

func TestGoldenRule(t *testing.T) {
	bars := ruleCandles(t, "walk240")
	i := len(bars) - 1
	s := indicator.Summary(bars)
	flips := []indicator.Flip{{Time: bars[i].Time, Signal: "sell"}}
	impulses := []indicator.Impulse{{Time: bars[i].Time, Direction: "up"}}
	emaDistance := (bars[i].Close - s.EMA.EMA20) / s.ATR14
	vwapDistance := (bars[i].Close - s.VWAP) / s.ATR14
	input := slices.Clone(bars)
	summary := *s
	for _, tc := range []struct {
		c        Condition
		boundary bool
		change   func()
	}{
		{Condition{Kind: "close_beyond", Dir: "above", Level: 80.35}, false, func() { input[i].Close++ }},
		{Condition{Kind: "price_cross", Dir: "up", Level: 80.45}, true, func() { input[i].High = 80.44 }},
		{Condition{Kind: "volume_ratio", Threshold: 0.57}, true, func() { summary.Volume.Ratio20 = new(0.56) }},
		{Condition{Kind: "rsi", Comparator: "<=", Threshold: 49}, true, func() { summary.RSI14++ }},
		{Condition{Kind: "atr_distance", Reference: "ema20", Comparator: ">=", Threshold: emaDistance}, true, func() { input[i].Close-- }},
		{Condition{Kind: "vwap_distance", Comparator: "<=", Threshold: vwapDistance}, true, func() { input[i].Close++ }},
		{Condition{Kind: "ema_position", Reference: "ema20", Dir: "above"}, false, func() { input[i].Close++ }},
		{Condition{Kind: "extreme_distance", Reference: "high", Threshold: 1.12}, true, func() { summary.Extremes.HighATR = new(1.13) }},
		{Condition{Kind: "fresh_flip"}, true, func() { input[i].Time = bars[i-1].Time }},
		{Condition{Kind: "impulse"}, true, func() { input[i].Time = bars[i-1].Time }},
	} {
		t.Run(tc.c.Kind, func(t *testing.T) {
			r := ruleFor(tc.c)
			input[i], summary = bars[i], *s
			if tc.c.Kind == "ema_position" {
				summary.EMA.EMA20 = input[i].Close
			}
			check := func(want RuleResult) {
				t.Helper()
				if got := r.Evaluate(input, i, &summary, flips, impulses); got != want {
					t.Fatalf("got %+v want %+v", got, want)
				}
			}
			input[i].Forming = true
			check(waiting)
			input[i].Forming = false
			input[i-14].Forming = true
			short := input[i-14:]
			if got := r.Evaluate(short, 14, &summary, flips, impulses); got != waiting {
				t.Fatal(got)
			}
			input[i-14].Forming = false
			check(RuleResult{Fired: tc.boundary})
			tc.change()
			check(RuleResult{Fired: !tc.boundary})
		})
	}
}

func TestRuleAvailability(t *testing.T) {
	bars := ruleCandles(t, "walk240")
	s := indicator.Summary(bars)
	for _, tc := range []struct {
		c       Condition
		minBars int
		remove  func(*indicator.SummaryResult)
	}{
		{Condition{Kind: "ema_position", Reference: "ema50", Dir: "below"}, 50, func(s *indicator.SummaryResult) { s.EMA.EMA50 = nil }},
		{Condition{Kind: "ema_position", Reference: "ema200", Dir: "above"}, 200, func(s *indicator.SummaryResult) { s.EMA.EMA200 = nil }},
		{Condition{Kind: "atr_distance", Reference: "ema50", Comparator: ">="}, 50, func(s *indicator.SummaryResult) { s.ATR14 = -1 }},
		{Condition{Kind: "atr_distance", Reference: "level", Level: 80, Comparator: ">="}, 15, func(s *indicator.SummaryResult) { s.ATR14 = 0 }},
		{Condition{Kind: "atr_distance", Reference: "vwap", Comparator: "<="}, 15, func(s *indicator.SummaryResult) { s.VWAP = 0 }},
		{Condition{Kind: "rsi", Comparator: ">="}, 15, func(s *indicator.SummaryResult) { s.RSI14 = math.NaN() }},
		{Condition{Kind: "volume_ratio"}, 21, func(s *indicator.SummaryResult) { s.Volume.Ratio20 = nil }},
		{Condition{Kind: "extreme_distance", Reference: "high"}, 20, func(s *indicator.SummaryResult) { s.Extremes.HighATR = nil }},
		{Condition{Kind: "extreme_distance", Reference: "low"}, 20, func(s *indicator.SummaryResult) { s.Extremes.Window-- }},
		{Condition{Kind: "extreme_distance", Reference: "low", Comparator: "<=", Threshold: 1.6}, 20, func(s *indicator.SummaryResult) { s.ATR14 = 0 }},
	} {
		r := ruleFor(tc.c)
		input := bars[len(bars)-tc.minBars:]
		damaged := *s
		tc.remove(&damaged)
		for _, got := range []RuleResult{
			r.Evaluate(input[1:], len(input)-2, s, nil, nil),
			r.Evaluate(input, len(input)-1, &damaged, nil, nil),
			r.Evaluate(input, len(input)-1, nil, nil, nil),
			r.Evaluate(bars, len(bars)-2, s, nil, nil),
		} {
			if got != waiting {
				t.Errorf("%+v: got %+v", tc.c, got)
			}
		}
		if got := r.Evaluate(input, len(input)-1, s, nil, nil); got.Reason != "" || tc.c.Threshold == 1.6 && !got.Fired {
			t.Errorf("%+v: failed recovery %+v", tc.c, got)
		}
	}
}

func TestRuleAND(t *testing.T) {
	bars := ruleCandles(t, "walk240")
	i := len(bars) - 1
	s := indicator.Summary(bars)
	flips := []indicator.Flip{{Time: bars[i].Time, Signal: "buy"}}
	impulses := []indicator.Impulse{{Time: bars[i].Time, Direction: "down"}}
	yes := Condition{Kind: "impulse", Filter: "any"}
	no := Condition{Kind: "fresh_flip", Filter: "sell"}
	missing := Condition{Kind: "rsi", Comparator: ">="}
	news := Condition{Kind: "news_escalation"}
	for _, tc := range []struct {
		a, b Condition
		want RuleResult
	}{
		{yes, Condition{Kind: "fresh_flip", Filter: "buy"}, RuleResult{Fired: true}},
		{yes, no, RuleResult{}},
		{yes, Condition{Kind: "impulse", Filter: "buy"}, RuleResult{}},
		{no, missing, waiting},
		{news, missing, RuleResult{Reason: "news_escalation disabled"}},
		{news, yes, RuleResult{Reason: "news_escalation disabled"}},
	} {
		for _, r := range []Rule{ruleFor(tc.a, tc.b), ruleFor(tc.b, tc.a)} {
			r.Mode = "repeat"
			if got := r.Evaluate(bars, i, nil, flips, impulses); got != tc.want {
				t.Errorf("%+v got %+v", tc, got)
			}
		}
	}
	if got := ruleFor().Evaluate(bars, i, s, flips, impulses); got.Fired || !strings.Contains(got.Reason, "conditions") {
		t.Fatal(got)
	}
	for _, target := range []int{-1, len(bars)} {
		if got := ruleFor(yes).Evaluate(bars, target, s, flips, impulses); got != waiting {
			t.Fatal(got)
		}
	}
}

func TestRulePrefixReplay(t *testing.T) {
	bars := ruleCandles(t, "walk240")
	st, err := indicator.Supertrend(bars, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	flips := indicator.Flips(bars, st)
	impulses := indicator.Impulses(bars, 1, 20, 0)
	for i := range bars {
		prefix := bars[:i+1]
		s := indicator.Summary(prefix)
		earlyFlips := indicator.Flips(prefix, st[:i+1])
		earlyImpulses := indicator.Impulses(prefix, 1, 20, 0)
		for _, c := range []Condition{
			{Kind: "price_cross", Dir: "down", Level: 80},
			{Kind: "rsi", Comparator: ">=", Threshold: 50},
			{Kind: "fresh_flip"},
			{Kind: "impulse"},
		} {
			r := ruleFor(c)
			got := r.Evaluate(bars, i, s, flips, impulses)
			if want := r.Evaluate(prefix, i, s, earlyFlips, earlyImpulses); got != want {
				t.Fatalf("bar %d %s: batch %+v prefix %+v", i, c.Kind, got, want)
			}
		}
	}
}
