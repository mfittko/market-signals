package research

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/mfittko/market-signals/platform/internal/backtest"
)

const maxGapMinutes, maxHoldMinutes, methodSessions = 5, 1380, "sessions/v1"

// Plan is the fixed trade plan checked on earlier sessions.
type Plan struct {
	Instrument  string    `json:"instrument"`
	Side        string    `json:"side"`
	Entry       float64   `json:"entry"`
	Stop        float64   `json:"stop"`
	Target      float64   `json:"target"`
	HoldMinutes int       `json:"holdMinutes"`
	Decision    time.Time `json:"decision"`
}

// Session is one usable New York date with the open of its entry bar and its
// total missing minutes across the start, middle and end of the horizon.
type Session struct {
	Date           string    `json:"date"`
	Entry          time.Time `json:"entry"`
	MissingMinutes int       `json:"missingMinutes"`
}

// Result is the JSON object that the replay command prints.
type Result struct {
	Method        string         `json:"method"`
	Mode          string         `json:"mode"`
	SpecSHA256    string         `json:"specSha256"`
	DataSHA256    string         `json:"dataSha256"`
	Plan          Plan           `json:"plan"`
	MaxGapMinutes int            `json:"maxGapMinutes"`
	ExaminedDates int            `json:"examinedDates"`
	Excluded      map[string]int `json:"excluded"`
	Sessions      []Session      `json:"sessions"`
}

type sessionRange struct {
	date                       string
	start, end, missingMinutes int
}

// ParsePlan decodes and checks one plan against the spec's instrument.
func ParsePlan(spec Spec, b []byte) (Plan, error) {
	if trimmed := bytes.TrimSpace(b); len(trimmed) == 0 || trimmed[0] != '{' {
		return Plan{}, fmt.Errorf("plan: the plan must be a JSON object with the plan fields; correct or remove the plan file")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return Plan{}, fmt.Errorf("plan: %v; correct the plan file", err)
	}
	var p Plan
	var decision string
	fields := map[string]any{"instrument": &p.Instrument, "side": &p.Side, "entry": &p.Entry, "stop": &p.Stop, "target": &p.Target, "holdMinutes": &p.HoldMinutes, "decision": &decision}
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		dst, ok := fields[k]
		if !ok {
			return Plan{}, fmt.Errorf("plan: unknown field %q; remove the field", k)
		}
		if err := json.Unmarshal(raw[k], dst); err != nil {
			return Plan{}, fmt.Errorf("plan: %s has the wrong type or format; set %s to its corrected value", k, k)
		}
	}
	if p.Instrument != spec.Instrument.Name {
		return Plan{}, fmt.Errorf("plan: instrument %q is not the spec's %q; set instrument to %q", p.Instrument, spec.Instrument.Name, spec.Instrument.Name)
	}
	if p.Side != "long" && p.Side != "short" {
		return Plan{}, fmt.Errorf("plan: side %q must be \"long\" or \"short\"; set side to \"long\" or \"short\"", p.Side)
	}
	levels := map[string]float64{"entry": p.Entry, "stop": p.Stop, "target": p.Target}
	for _, name := range []string{"entry", "stop", "target"} {
		if v := levels[name]; !(v > 0) || math.IsInf(v, 0) {
			return Plan{}, fmt.Errorf("plan: %s %v must be > 0; set %s to a positive number", name, v, name)
		}
	}
	if p.HoldMinutes < 1 || p.HoldMinutes > maxHoldMinutes {
		return Plan{}, fmt.Errorf("plan: holdMinutes %d must be from 1 to 1380; set holdMinutes from 1 to 1380", p.HoldMinutes)
	}
	if decision == "" {
		return Plan{}, fmt.Errorf("plan: decision is missing; set decision to an RFC 3339 time such as 2026-10-01T14:00:00Z")
	}
	dec, err := time.Parse(time.RFC3339, decision)
	if err != nil {
		return Plan{}, fmt.Errorf("plan: decision %q is not an RFC 3339 time; set decision to an RFC 3339 time", decision)
	}
	p.Decision = dec
	long := p.Side == "long"
	levels = map[string]float64{"stop": p.Stop, "target": p.Target}
	for _, name := range []string{"stop", "target"} {
		v, above := levels[name], (name == "target") == long
		if above && v <= p.Entry {
			return Plan{}, fmt.Errorf("plan: %s %v must be above entry %v; set %s above %v", name, v, p.Entry, name, p.Entry)
		}
		if !above && v >= p.Entry {
			return Plan{}, fmt.Errorf("plan: %s %v must be below entry %v; set %s below %v", name, v, p.Entry, name, p.Entry)
		}
	}
	return p, nil
}

// cutAt returns the bars whose end is at or before the decision time.
func cutAt(bid, ask []backtest.Candle, decision time.Time, bar time.Duration) ([]backtest.Candle, []backtest.Candle) {
	n := 0
	for n < len(bid) && !bid[n].Time.Add(bar).After(decision) {
		n++
	}
	return bid[:n], ask[:n]
}

func nyDay(t time.Time) time.Time {
	l := t.In(newYork)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, newYork)
}

func ceilBar(t time.Time, bar time.Duration) time.Time {
	tr := t.Truncate(bar)
	if tr.Before(t) {
		tr = tr.Add(bar)
	}
	return tr
}

func validQuote(bid, ask backtest.Candle) bool {
	for _, c := range []backtest.Candle{bid, ask} {
		for _, p := range []float64{c.Open, c.High, c.Low, c.Close} {
			if math.IsNaN(p) || math.IsInf(p, 0) || p <= 0 {
				return false
			}
		}
		if c.High < c.Open || c.High < c.Close || c.Low > c.Open || c.Low > c.Close {
			return false
		}
	}
	return ask.Open >= bid.Open && ask.High >= bid.High && ask.Low >= bid.Low && ask.Close >= bid.Close
}

// selectSessions returns the usable sessions as index ranges of the cut bars and
// the count of each excluded reason. It cuts the bars before any day is examined.
func selectSessions(s Spec, p Plan, bid, ask []backtest.Candle) ([]sessionRange, map[string]int, int) {
	excluded := map[string]int{"closed": 0, "no_entry": 0, "quote": 0, "gap": 0, "short": 0}
	bar := time.Duration(s.Feed.BarSeconds) * time.Second
	bid, ask = cutAt(bid, ask, p.Decision, bar)
	if len(bid) == 0 {
		return nil, excluded, 0
	}
	decNY := p.Decision.In(newYork)
	delay := time.Duration(s.Experiment.Timing.DecisionDelayMs.Value * float64(time.Millisecond))
	firstDay, decisionDay := nyDay(bid[0].Time), nyDay(p.Decision)
	start, examined := 0, 0
	var ranges []sessionRange
	for d := firstDay; d.Before(decisionDay); d = d.AddDate(0, 0, 1) {
		examined++
		key := d.Format("2006-01-02")
		dayEnd := start
		for dayEnd < len(bid) && bid[dayEnd].Time.In(newYork).Format("2006-01-02") == key {
			dayEnd++
		}
		clock := time.Date(d.Year(), d.Month(), d.Day(), decNY.Hour(), decNY.Minute(), decNY.Second(), decNY.Nanosecond(), newYork)
		expected := ceilBar(clock.Add(delay), bar)
		entryPos := -1
		for i := start; i < len(bid); i++ {
			if !bid[i].Time.Before(expected) {
				entryPos = i
				break
			}
		}
		start = dayEnd
		if entryPos < 0 {
			excluded["closed"]++
			continue
		}
		pre := 0
		if bid[entryPos].Time.After(expected) {
			pre = int(bid[entryPos].Time.Sub(expected) / time.Minute)
		}
		if pre > maxGapMinutes {
			if !bid[entryPos].Time.Before(expected.Add(time.Duration(p.HoldMinutes) * time.Minute)) {
				excluded["closed"]++
			} else {
				excluded["no_entry"]++
			}
			continue
		}
		horizonEnd := bid[entryPos].Time.Add(time.Duration(p.HoldMinutes) * time.Minute)
		end := entryPos
		for end < len(bid) && bid[end].Time.Before(horizonEnd) {
			end++
		}
		badQuote := false
		for k := entryPos; k < end; k++ {
			if !validQuote(bid[k], ask[k]) {
				badQuote = true
				break
			}
		}
		if badQuote {
			excluded["quote"]++
			continue
		}
		missing, gap := pre, false
		for k := entryPos + 1; k < end; k++ {
			m := int(bid[k].Time.Sub(bid[k-1].Time)/time.Minute) - 1
			if m < 0 {
				m = 0
			}
			if m > maxGapMinutes {
				gap = true
				break
			}
			missing += m
		}
		if gap {
			excluded["gap"]++
			continue
		}
		endMissing := int(horizonEnd.Sub(bid[end-1].Time)/time.Minute) - 1
		if endMissing < 0 {
			endMissing = 0
		}
		if endMissing > maxGapMinutes || horizonEnd.After(p.Decision) {
			excluded["short"]++
			continue
		}
		missing += endMissing
		ranges = append(ranges, sessionRange{date: key, start: entryPos, end: end, missingMinutes: missing})
	}
	return ranges, excluded, examined
}

// Sessions reads the spec, plan and export from memory and returns the usable
// sessions of the plan and the reason counts for the other dates.
func Sessions(specJSON, planJSON []byte, data io.Reader) (Result, error) {
	s, err := ParseSpec(specJSON)
	if err != nil {
		return Result{}, err
	}
	p, err := ParsePlan(s, planJSON)
	if err != nil {
		return Result{}, err
	}
	bid, ask, err := Load(s, data)
	if err != nil {
		return Result{}, err
	}
	ranges, excluded, examined := selectSessions(s, p, bid, ask)
	specSum := sha256.Sum256(specJSON)
	res := Result{Method: methodSessions, Mode: "retrospective", SpecSHA256: hex.EncodeToString(specSum[:]), DataSHA256: s.Dataset.SHA256, Plan: p, MaxGapMinutes: maxGapMinutes, ExaminedDates: examined, Excluded: excluded, Sessions: make([]Session, 0, len(ranges))}
	for _, r := range ranges {
		res.Sessions = append(res.Sessions, Session{r.date, bid[r.start].Time.UTC(), r.missingMinutes})
	}
	return res, nil
}
