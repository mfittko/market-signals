package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
)

const RuleVersion = 1

const DefaultCooldownBars = 5

// MaxCooldownBars keeps the cooldown of the longest timeframe, H99, inside time.Duration.
const MaxCooldownBars = 10_000

// Rule describes one market series. Scheduling and delivery belong to the caller.
type Rule struct {
	Version      int         `json:"version"`
	Instrument   string      `json:"instrument"`
	Timeframe    string      `json:"timeframe"`
	Conditions   []Condition `json:"conditions"`
	CooldownBars int         `json:"cooldownBars"`
	ExpiresAt    time.Time   `json:"expiresAt"`
	Mode         string      `json:"mode"`
}

// Condition always encodes Threshold, because 0 is a valid threshold and a rule write refuses a missing one.
type Condition struct {
	Kind       string  `json:"kind"`
	Dir        string  `json:"dir,omitempty"`
	Level      float64 `json:"level,omitempty"`
	Reference  string  `json:"reference,omitempty"`
	Comparator string  `json:"comparator,omitempty"`
	Threshold  float64 `json:"threshold"`
	Filter     string  `json:"filter,omitempty"`
}

type ConditionInfo struct {
	Scope     string
	PriceOnly bool
	Tripwire  bool
	Disabled  bool
	Threshold bool // the kind compares with Condition.Threshold
}

// ConditionKind returns the zero value for an unknown kind.
func ConditionKind(kind string) ConditionInfo {
	switch kind {
	case "close_beyond", "price_cross":
		return ConditionInfo{Scope: "market", PriceOnly: true, Tripwire: true}
	case "volume_ratio", "rsi", "atr_distance", "vwap_distance", "extreme_distance":
		return ConditionInfo{Scope: "market", Threshold: true}
	case "ema_position", "fresh_flip":
		return ConditionInfo{Scope: "market"}
	case "impulse":
		return ConditionInfo{Scope: "market", Tripwire: true}
	case "news_escalation":
		return ConditionInfo{Scope: "market", Tripwire: true, Disabled: true}
	case "adverse_pct", "adverse_atr", "no_progress", "opposite_flip":
		return ConditionInfo{Scope: "position", Tripwire: true}
	case "feed_stale":
		return ConditionInfo{Scope: "operational", Tripwire: true}
	}
	return ConditionInfo{}
}

// ParseRule decodes one JSON object and fills the default mode and cooldown. It refuses an unknown field, a missing
// threshold and an unreadable expiry. Check validates the rest.
func ParseRule(data []byte) (Rule, error) {
	strict := func(data []byte, v any) error {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		return dec.Decode(v)
	}
	var b struct {
		Version      int             `json:"version"`
		Instrument   string          `json:"instrument"`
		Timeframe    string          `json:"timeframe"`
		Conditions   json.RawMessage `json:"conditions"` // raw, because a repeated key decodes into the elements of the first
		CooldownBars *int            `json:"cooldownBars"`
		ExpiresAt    string          `json:"expiresAt"`
		Mode         string          `json:"mode"`
	}
	if err := strict(data, &b); err != nil {
		return Rule{}, fmt.Errorf("invalid JSON body: %w", err)
	}
	var conditions []struct {
		Condition
		Threshold *float64 `json:"threshold"` // hides Condition.Threshold, so a missing one is not read as 0
	}
	if b.Conditions != nil { // Check refuses missing conditions
		if err := strict(b.Conditions, &conditions); err != nil {
			return Rule{}, fmt.Errorf("conditions: %w", err)
		}
	}
	rule := Rule{Version: b.Version, Instrument: b.Instrument, Timeframe: b.Timeframe, CooldownBars: DefaultCooldownBars, Mode: "once"}
	for i, in := range conditions {
		c := in.Condition
		if in.Threshold != nil {
			c.Threshold = *in.Threshold
		} else if ConditionKind(c.Kind).Threshold {
			return Rule{}, fmt.Errorf("conditions[%d].threshold: required for %s", i, c.Kind)
		}
		rule.Conditions = append(rule.Conditions, c)
	}
	if b.CooldownBars != nil {
		rule.CooldownBars = *b.CooldownBars
	}
	if b.Mode != "" {
		rule.Mode = b.Mode
	}
	if b.ExpiresAt != "" { // Check refuses a missing expiry
		at, err := time.Parse(time.RFC3339, b.ExpiresAt)
		if err != nil {
			return Rule{}, fmt.Errorf("expiresAt: expected an RFC 3339 time")
		}
		rule.ExpiresAt = at
	}
	return rule, nil
}

func (r Rule) Check() error {
	switch {
	case r.Version != RuleVersion:
		return fmt.Errorf("version: expected %d", RuleVersion)
	case !InstrumentShape.MatchString(r.Instrument):
		return fmt.Errorf("instrument: invalid symbol")
	case len(r.Conditions) < 1 || len(r.Conditions) > 4:
		return fmt.Errorf("conditions: expected 1 to 4")
	case r.ExpiresAt.IsZero():
		return fmt.Errorf("expiresAt: required")
	case r.CooldownBars < 0:
		return fmt.Errorf("cooldownBars: must be nonnegative")
	case r.CooldownBars > MaxCooldownBars:
		return fmt.Errorf("cooldownBars: must be at most %d", MaxCooldownBars)
	case r.Mode != "once" && r.Mode != "repeat":
		return fmt.Errorf("mode: expected once or repeat")
	}
	if _, err := GranularityDuration(r.Timeframe); err != nil {
		return fmt.Errorf("timeframe: %w", err)
	}
	for i, c := range r.Conditions {
		if err := c.check(); err != nil {
			return fmt.Errorf("conditions[%d].%w", i, err)
		}
	}
	return nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (c Condition) check() error {
	info := ConditionKind(c.Kind)
	if info.Scope != "market" {
		return fmt.Errorf("kind: %q is not a market condition", c.Kind)
	}
	if info.PriceOnly || (c.Kind == "atr_distance" && c.Reference == "level") {
		if !pos(c.Level) {
			return fmt.Errorf("level: expected positive price")
		}
	} else if c.Level != 0 {
		return fmt.Errorf("level: unexpected")
	}
	switch c.Kind {
	case "price_cross":
		if c.Dir != "up" && c.Dir != "down" {
			return fmt.Errorf("dir: expected up or down")
		}
	case "close_beyond", "ema_position":
		if c.Dir != "above" && c.Dir != "below" {
			return fmt.Errorf("dir: expected above or below")
		}
	default:
		if c.Dir != "" {
			return fmt.Errorf("dir: unexpected")
		}
	}
	switch c.Kind {
	case "atr_distance":
		if c.Reference != "ema20" && c.Reference != "ema50" && c.Reference != "vwap" && c.Reference != "level" {
			return fmt.Errorf("reference: expected ema20, ema50, vwap or level")
		}
	case "ema_position":
		if c.Reference != "ema20" && c.Reference != "ema50" && c.Reference != "ema200" {
			return fmt.Errorf("reference: expected ema20, ema50 or ema200")
		}
	case "extreme_distance":
		if c.Reference != "high" && c.Reference != "low" {
			return fmt.Errorf("reference: expected high or low")
		}
	default:
		if c.Reference != "" {
			return fmt.Errorf("reference: unexpected")
		}
	}
	if !finite(c.Threshold) {
		return fmt.Errorf("threshold: expected finite value")
	}
	switch c.Kind {
	case "volume_ratio", "extreme_distance":
		if c.Threshold < 0 {
			return fmt.Errorf("threshold: must be nonnegative")
		}
		fixed := ">="
		if c.Kind == "extreme_distance" {
			fixed = "<="
		}
		if c.Comparator != "" && c.Comparator != fixed {
			return fmt.Errorf("comparator: invalid for %s", c.Kind)
		}
	case "rsi", "atr_distance", "vwap_distance":
		if c.Comparator != ">=" && c.Comparator != "<=" {
			return fmt.Errorf("comparator: expected >= or <=")
		}
		if c.Kind == "rsi" && (c.Threshold < 0 || c.Threshold > 100) {
			return fmt.Errorf("threshold: RSI must be between 0 and 100")
		}
	default:
		if c.Comparator != "" {
			return fmt.Errorf("comparator: unexpected")
		}
		if c.Threshold != 0 {
			return fmt.Errorf("threshold: unexpected")
		}
	}
	if c.Filter != "" && c.Kind != "fresh_flip" && c.Kind != "impulse" {
		return fmt.Errorf("filter: unexpected")
	}
	if c.Filter != "" && c.Filter != "any" && c.Filter != "buy" && c.Filter != "sell" {
		return fmt.Errorf("filter: expected buy, sell or any")
	}
	return nil
}

// RuleResult distinguishes a false match (empty reason) from unavailable data.
type RuleResult struct {
	Fired  bool
	Reason string
}

// Evaluate reads a chronological series through target, the summary as of that
// candle and events for this series. Event slices may include other timestamps.
func (r Rule) Evaluate(bars []indicator.Candle, target int, s *indicator.SummaryResult, flips []indicator.Flip, impulses []indicator.Impulse) RuleResult {
	if err := r.Check(); err != nil {
		return RuleResult{Reason: err.Error()}
	}
	for _, c := range r.Conditions {
		if ConditionKind(c.Kind).Disabled {
			return RuleResult{Reason: c.Kind + " disabled"}
		}
	}
	wait := RuleResult{Reason: "waiting for data"}
	if target < 0 || target >= len(bars) || bars[target].Forming || bars[target].Time == "" {
		return wait
	}
	bar := bars[target]
	count := 1
	var prev float64
	for i := target - 1; i >= 0 && count < 200; i-- {
		if !bars[i].Forming {
			if count == 1 {
				prev = bars[i].Close
			}
			count++
		}
	}
	if count < 15 {
		return wait
	}
	fired := true
	for _, c := range r.Conditions {
		match, available := c.match(bar, prev, count, s, flips, impulses)
		if !available {
			return wait
		}
		fired = fired && match
	}
	return RuleResult{Fired: fired}
}

func (c Condition) match(bar indicator.Candle, prev float64, count int, s *indicator.SummaryResult, flips []indicator.Flip, impulses []indicator.Impulse) (bool, bool) {
	accept := func(signal string) bool {
		return (signal == "buy" || signal == "sell") && (c.Filter == "" || c.Filter == "any" || c.Filter == signal)
	}
	switch c.Kind {
	case "close_beyond":
		return c.beyond(bar.Close, c.Level), pos(bar.Close)
	case "price_cross":
		if c.Dir == "up" {
			return prev < c.Level && bar.High >= c.Level, pos(prev) && pos(bar.High)
		}
		return prev > c.Level && bar.Low <= c.Level, pos(prev) && pos(bar.Low)
	case "fresh_flip":
		for _, f := range flips {
			if f.Time == bar.Time && accept(f.Signal) {
				return true, true
			}
		}
		return false, true
	case "impulse":
		for _, e := range impulses {
			if e.Time == bar.Time && (e.Direction == "up" && accept("buy") || e.Direction == "down" && accept("sell")) {
				return true, true
			}
		}
		return false, true
	}
	if s == nil || s.AsOf != bar.Time {
		return false, false
	}
	switch c.Kind {
	case "volume_ratio":
		v := s.Volume.Ratio20
		if count < 21 || v == nil {
			return false, false
		}
		return *v >= c.Threshold, finite(*v) && *v >= 0
	case "rsi":
		return c.compare(s.RSI14), s.RSI14 >= 0 && s.RSI14 <= 100
	case "extreme_distance":
		if count < 20 || s.Extremes.Window != 20 || !pos(s.ATR14) {
			return false, false
		}
		v := &s.Extremes.LowATR
		if c.Reference == "high" {
			v = s.Extremes.HighATR
		}
		if v == nil {
			return false, false
		}
		return *v <= c.Threshold, finite(*v) && *v >= 0
	}

	ref := s.VWAP
	switch c.Reference {
	case "level":
		ref = c.Level
	case "ema20":
		ref = s.EMA.EMA20
	case "ema50":
		if count < 50 || s.EMA.EMA50 == nil {
			return false, false
		}
		ref = *s.EMA.EMA50
	case "ema200":
		if count < 200 || s.EMA.EMA200 == nil {
			return false, false
		}
		ref = *s.EMA.EMA200
	}
	if !pos(bar.Close) || !pos(ref) {
		return false, false
	}
	if c.Kind == "ema_position" {
		return c.beyond(bar.Close, ref), true
	}
	if !pos(s.ATR14) {
		return false, false
	}
	distance := (bar.Close - ref) / s.ATR14
	return c.compare(distance), finite(distance)
}

func (c Condition) beyond(close, level float64) bool {
	return c.Dir == "above" && close > level || c.Dir == "below" && close < level
}

func (c Condition) compare(v float64) bool {
	return c.Comparator == ">=" && v >= c.Threshold || c.Comparator == "<=" && v <= c.Threshold
}
