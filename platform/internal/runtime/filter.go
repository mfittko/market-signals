package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

const flipKind = "supertrend-flip"

var (
	filterLimit   = 90 * time.Second // shared by the primary and the fallback attempt
	fallbackFloor = 5 * time.Second  // a shorter fallback would fail on its own timeout
	verdictJSON   = regexp.MustCompile(`\{[^{}]*"alert"[^{}]*\}`)
	// The engine's failure labels, matched against Go error texts: the gateway writes "status 500".
	filterErrorKinds = []struct {
		re    *regexp.Regexp
		label string
	}{
		{regexp.MustCompile(`(?i)no verdict json`), "no answer"},
		{regexp.MustCompile(`(?i)(http|status) 5\d\d`), "server error"},
		{regexp.MustCompile(`(?i)timeout`), "timeout"},
	}
)

// FilterProvider is one filter model. Name labels it in a fallback or failure reason.
type FilterProvider struct {
	Name string
	Chat Chatter
}

// FlipInput is one fresh flip that the engine would judge after recording it with notify on.
type FlipInput struct {
	Instrument, Granularity string
	Candles                 []marketdata.Candle // closed bars, oldest first; the last flip is judged
	History                 []alert.Signal      // earlier flips with OutcomePct, newest first
	Notes, Memories         string              // the last 1500 notes characters and memory.Context
	Sentinel                any                 // the sentinel block, nil without news
	Settings                map[string]any      // consoleUrl and filterMaxCompletionTokens
	Location                *time.Location
	System                  string // the filter gate prompt of prompt.List
	PromptVersion           any
	Providers               []FilterProvider // primary, then an optional fallback; none leaves the flip unfiltered
}

// FlipSnapshot is the signal_snapshots row of the flip.
type FlipSnapshot struct {
	Snapshot                         *indicator.Axis
	Verdict                          string
	Model, PromptHash, PromptVersion *string
}

// FlipDecision is the replayed outcome. Row assumes a successful send when Event is present.
type FlipDecision struct {
	Row      alert.Signal
	Snapshot *FlipSnapshot // nil below 30 bars, where the engine records none
	Event    *alert.Event  // nil when the filter suppresses the flip
}

// DecideFlip runs the engine's flip filter on the last flip of the window. It returns the event only after the
// verdict, and a failed filter permits the alert with a "filter error:" reason. Nothing is stored or sent.
func DecideFlip(ctx context.Context, in FlipInput) (FlipDecision, error) {
	bars := marketdata.IndicatorCandles(in.Candles)
	st, err := indicator.Supertrend(bars, 10, 3)
	if err != nil {
		return FlipDecision{}, err
	}
	flips := indicator.Flips(bars, st)
	if len(flips) == 0 {
		return FlipDecision{}, errors.New("no flip in the window")
	}
	f := flips[len(flips)-1]
	at := in.Candles[f.Index].Time
	d := FlipDecision{Row: alert.Signal{Instrument: in.Instrument, Granularity: in.Granularity, Time: at, Kind: flipKind,
		Signal: f.Signal, Price: &f.Price, WinRate: indicator.WinRate(flips)}}
	axis := indicator.AxisSnapshot(bars[:f.Index+1], in.Instrument, in.Granularity, f.Signal)
	if axis != nil {
		d.Snapshot = &FlipSnapshot{Snapshot: axis}
	}

	filtered, suppress := len(in.Providers) > 0, false
	var reason *string
	if filtered {
		user, err := filterPayload(in, f, flips, st[len(st)-1], axis)
		if err != nil {
			return FlipDecision{}, err
		}
		tokens := 16384.0
		if n, ok := in.Settings["filterMaxCompletionTokens"].(float64); ok && n > 0 {
			tokens = n
		}
		v, producer, model, err := askFilter(ctx, in.Providers, in.System, user, tokens)
		if err != nil {
			r := jsSlice("filter error: "+err.Error(), 90)
			reason = &r
		} else {
			// Only a literal false suppresses. shortcut: a non-string reason counts as none; the schema asks for text.
			suppress = v["alert"] == false
			if r, ok := v["reason"].(string); ok {
				if producer != in.Providers[0].Name {
					r += " [fallback: " + producer + "]"
				}
				reason = &r
			}
		}
		if d.Snapshot != nil {
			sum := sha256.Sum256([]byte(in.System))
			hash, version := hex.EncodeToString(sum[:4]), fmt.Sprint(in.PromptVersion)
			d.Snapshot.PromptHash, d.Snapshot.PromptVersion = &hash, &version
			if model != "" {
				d.Snapshot.Model = &model
			}
		}
	}

	verdict := map[bool]string{false: "unfiltered", true: "alert"}[filtered]
	if suppress {
		verdict = "suppress"
	}
	d.Row.Verdict, d.Row.Reason = &verdict, reason
	if d.Snapshot != nil {
		d.Snapshot.Verdict = verdict
	}
	if suppress {
		return d, nil
	}
	d.Row.Notified = 1
	num := func(n float64) string { b, _ := json.Marshal(n); return string(b) } // JS number text
	wr, low, extra := "?", "", ""
	if w := d.Row.WinRate; w != nil {
		wr = num(*w)
		if !filtered && *w < 30 {
			low = " [low-confidence]"
		}
	}
	if reason != nil && *reason != "" {
		extra = " — " + *reason
	}
	base, _ := in.Settings["consoleUrl"].(string)
	d.Event = &alert.Event{Kind: flipKind, Instrument: in.Instrument, Timeframe: in.Granularity, BarTime: at,
		Message: fmt.Sprintf("%s %s %s @ %s — flip %s, win rate %s%%%s%s", in.Instrument, in.Granularity,
			strings.ToUpper(f.Signal), num(in.Candles[len(in.Candles)-1].Close), at.In(in.Location).Format("15:04"), wr, low, extra),
		DeepLink: alert.DeepLink(base, in.Instrument, in.Granularity, at, flipKind)}
	return d, nil
}

// filterPayload is the engine's buildFilterPayload as JSON text, with local times in in.Location.
func filterPayload(in FlipInput, f indicator.Flip, flips []indicator.Flip, last indicator.STBar, axis *indicator.Axis) (string, error) {
	cs, hm := in.Candles, func(t time.Time) string { return t.In(in.Location).Format("15:04") }
	recent := []map[string]any{}
	for _, c := range cs[max(0, len(cs)-12):] {
		recent = append(recent, map[string]any{"t": hm(c.Time), "o": c.Open, "h": c.High, "l": c.Low, "c": c.Close, "v": c.Volume})
	}
	var sum float64
	win := cs[max(0, len(cs)-21) : len(cs)-1]
	for _, c := range win {
		sum += c.Volume
	}
	volume := map[string]any{"flipVolume": cs[f.Index].Volume, "avg20": nil, "ratio": nil}
	if sum != 0 { // an empty or all-zero window has no average
		avg := sum / float64(len(win))
		volume["avg20"], volume["ratio"] = indicator.ToFixed(avg, 1), indicator.ToFixed(cs[f.Index].Volume/avg, 2)
	}
	var total float64
	for i := range flips[:len(flips)-1] {
		dir := 1.0
		if flips[i].Signal != "buy" {
			dir = -1
		}
		total += indicator.ToFixed(dir*(flips[i+1].Price-flips[i].Price)/flips[i].Price*100, 3)
	}
	past := []map[string]any{}
	for _, s := range in.History {
		past = append(past, map[string]any{"time": s.Time.In(in.Location).Format("02/01 15:04"), "signal": s.Signal,
			"price": s.Price, "verdict": s.Verdict, "outcomePct": s.OutcomePct})
	}
	payload := map[string]any{
		"current": map[string]any{"index": f.Index, "time": hm(cs[f.Index].Time), "signal": f.Signal, "price": f.Price,
			"barsAgo": len(cs) - 1 - f.Index, "fresh": true, "timezone": in.Location.String(), "close": cs[len(cs)-1].Close,
			"trend": last.Trend, "supertrend": indicator.ToFixed(last.Value, 4), "granularity": in.Granularity},
		"backtestWindow":         map[string]any{"winRatePct": indicator.WinRate(flips), "totalReturnPct": indicator.ToFixed(total, 3), "trades": len(flips)},
		"recentCandles":          recent,
		"volumeContext":          volume,
		"pastSignals30mOutcomes": past,
		"axisGate":               nil,
		"traderNotes":            in.Notes,
	}
	if axis != nil {
		payload["axisGate"] = axis.Axes
	}
	if in.Memories != "" {
		payload["traderMemories"] = in.Memories
	}
	if in.Sentinel != nil {
		payload["sentinel"] = in.Sentinel
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // JSON.stringify keeps <, > and & as they are
	err := enc.Encode(payload)
	return strings.TrimSuffix(b.String(), "\n"), err
}

// askFilter asks the primary, then the fallback with whatever remains of one shared limit. It returns the
// verdict object, the provider that produced it and the primary's model.
func askFilter(ctx context.Context, ps []FilterProvider, system, user string, tokens float64) (map[string]any, string, string, error) {
	deadline := time.Now().Add(filterLimit)
	ctx = WithCall(ctx, "alert_filter", 0)
	ask := func(p FilterProvider) (map[string]any, string, error) {
		c, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		msg, u, err := p.Chat.Chat(c, map[string]any{
			"messages":              []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": user}},
			"max_completion_tokens": tokens, "response_format": map[string]any{"type": "json_object"}, "temperature": 0,
		})
		if err != nil {
			return nil, u.Model, err
		}
		v, err := parseVerdict(contentOf(msg))
		return v, u.Model, err
	}
	v, model, err := ask(ps[0])
	if err == nil || len(ps) < 2 || time.Until(deadline) < fallbackFloor {
		return v, ps[0].Name, model, err
	}
	v, _, ferr := ask(ps[1])
	if ferr == nil {
		return v, ps[1].Name, model, nil
	}
	// Both names must fit the 90-character reason, so the label replaces the raw text when one matches.
	raw, kind, suffix := ferr.Error(), "other", ""
	for _, k := range filterErrorKinds {
		if k.re.MatchString(raw) {
			kind = k.label
			break
		}
	}
	if kind == "other" {
		suffix = ": " + jsSlice(raw, 24)
	}
	return nil, "", model, fmt.Errorf("both failed (%s+%s) [%s]%s", ps[0].Name, ps[1].Name, kind, suffix)
}

// parseVerdict reads a whole JSON verdict first, then the first flat object that names "alert".
func parseVerdict(out string) (map[string]any, error) {
	var v map[string]any
	if json.Unmarshal([]byte(out), &v) == nil {
		if _, ok := v["alert"].(bool); ok {
			return v, nil
		}
	}
	m := verdictJSON.FindString(out)
	if m == "" {
		return nil, errors.New("no verdict JSON in provider output")
	}
	v = nil
	return v, json.Unmarshal([]byte(m), &v)
}

// jsSlice cuts s to n UTF-16 code units, as String.prototype.slice(0, n) does.
func jsSlice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}
