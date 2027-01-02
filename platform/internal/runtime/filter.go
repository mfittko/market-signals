package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/say"
)

const flipKind = "supertrend-flip"

var (
	filterLimit   = 90 * time.Second // shared by the primary and the fallback attempt
	fallbackFloor = 5 * time.Second  // a shorter fallback would fail on its own timeout
	verdictJSON   = regexp.MustCompile(`\{[^{}]*"alert"[^{}]*\}`)
	// The engine's failure labels and "overloaded", matched against the engine's error texts that engineError writes.
	// The first match wins.
	filterErrorKinds = []struct {
		re    *regexp.Regexp
		label string
	}{
		{regexp.MustCompile(`(?i)no verdict json`), "no answer"},
		{regexp.MustCompile(`(?i)http 529`), "overloaded"},
		{regexp.MustCompile(`(?i)http 5\d\d`), "server error"},
		{regexp.MustCompile(`(?i)timeout`), "timeout"},
	}
)

// engineError words a gateway failure as the engine's provider call does, so the keyword that the engine's
// classifyFilterError reads stays ahead of the 90-unit reason cut. The gateway speaks only the OpenAI request
// shape, as the engine's "openai" branch does, and keeps no reply body, so the text ends after the status.
func engineError(err error) error {
	var m *ModelError
	switch {
	case !errors.As(err, &m):
		return err
	case m.Reason == ReasonTimeout:
		return errors.New("The operation was aborted due to timeout") // the text of an AbortSignal.timeout
	case m.Status != 0:
		return fmt.Errorf("openai HTTP %d", m.Status)
	case m.Reason == ReasonProvider:
		return errors.New("fetch failed") // the text of a rejected fetch without a reply
	}
	return err
}

// FilterProvider is one filter model. Name labels it in a fallback or failure reason.
type FilterProvider struct {
	Name string
	Chat Chatter
}

// FlipInput is one fresh flip that the engine would judge after recording it with notify on.
type FlipInput struct {
	Instrument, Granularity string
	Candles                 []marketdata.Candle // closed bars, oldest first; the last flip is judged
	// History holds earlier flips with OutcomePct, newest first. Node sends the newest 20 signalOutcomes rows and
	// removes the current flip after that limit, so a caller passes at most those rows; the payload copies all of them.
	History         []alert.Signal
	Notes, Memories string // the last 1500 notes characters and memory.Context
	// Sentinel is the sentinel block as JSON text in the engine's key order; nil, empty or null without news. The
	// payload writes the bytes as they are, so they must not be HTML-escaped, as json.Marshal escapes <, > and &.
	Sentinel json.RawMessage
	Settings map[string]any // consoleUrl and filterMaxCompletionTokens
	// Location must be a named IANA zone such as Europe/Berlin, because the payload reports its name as the timezone.
	Location      *time.Location
	System        string           // the filter gate prompt of prompt.List
	PromptVersion any              // nil records no version
	Providers     []FilterProvider // primary, then an optional fallback; none leaves the flip unfiltered
}

// The decision types live in alert, so the flip hook can take a judge without importing runtime.
type (
	FlipSnapshot = alert.FlipSnapshot
	FlipDecision = alert.FlipDecision
)

// DecideFlip runs the engine's flip filter on the last flip of the window. It returns the event only after the
// verdict, and a failed filter permits the alert with a "filter error:" reason. When the filter call failed and
// ctx is cancelled, it returns ctx.Err() and no decision. Nothing is stored or sent.
func DecideFlip(ctx context.Context, in FlipInput) (FlipDecision, error) {
	if in.Location == nil {
		return FlipDecision{}, errors.New("flip input has no location")
	}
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
		tokens := verdictTokens(in.Settings["filterMaxCompletionTokens"])
		var v map[string]any
		var producer, model string
		// The engine builds the payload inside its fail-open guard, so a payload error permits the alert too.
		user, err := filterPayload(in, f, flips, st[len(st)-1], axis)
		if err == nil {
			v, producer, model, err = askVerdict(ctx, "alert_filter", in.Providers, in.System, user, tokens, parseVerdict)
		}
		if err != nil && errors.Is(ctx.Err(), context.Canceled) {
			return FlipDecision{}, ctx.Err()
		}
		if err != nil {
			r := jsSlice("filter error: "+err.Error(), 90)
			reason = &r
		} else {
			// Only a literal false suppresses.
			// shortcut: a non-string reason counts as none; stringify it like Node if a provider ever sends one.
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
			hash := hex.EncodeToString(sum[:4])
			d.Snapshot.PromptHash = &hash
			if in.PromptVersion != nil {
				version := fmt.Sprint(in.PromptVersion)
				d.Snapshot.PromptVersion = &version
			}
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
	lang := say.Language(in.Settings)
	num := func(n float64) string { b, _ := json.Marshal(n); return string(b) } // JS number text
	wr, extra := "?", ""
	if w := d.Row.WinRate; w != nil {
		wr = num(*w)
	}
	if reason != nil && *reason != "" {
		extra = " — " + *reason
	}
	// The hook renders the push text in its enqueue transaction, so a language change after the judge is not lost.
	render := func(lang string) string {
		low := ""
		if w := d.Row.WinRate; w != nil && !filtered && *w < 30 {
			low = " " + say.Format(lang, "[low-confidence]")
		}
		return say.Format(lang, "%s %s %s @ %s — flip %s, win rate %s%%%s%s", in.Instrument, in.Granularity,
			alert.DirectionText(lang, strings.ToUpper(f.Signal)), num(in.Candles[len(in.Candles)-1].Close), at.In(in.Location).Format("15:04"), wr, low, extra)
	}
	base, _ := in.Settings["consoleUrl"].(string)
	d.Render = render
	d.Event = &alert.Event{Kind: flipKind, Instrument: in.Instrument, Timeframe: in.Granularity, BarTime: at,
		Message: render(lang), DeepLink: alert.DeepLink(base, in.Instrument, in.Granularity, at, flipKind), Language: lang}
	return d, nil
}

// The filter payload types hold the fields in the order of the engine's buildFilterPayload, so the JSON text
// equals its JSON.stringify output.
type (
	filterBody struct {
		Current        filterCurrent      `json:"current"`
		BacktestWindow filterBacktest     `json:"backtestWindow"`
		RecentCandles  []filterCandle     `json:"recentCandles"`
		VolumeContext  filterVolume       `json:"volumeContext"`
		PastSignals    []filterPastSignal `json:"pastSignals30mOutcomes"`
		AxisGate       *indicator.Axes    `json:"axisGate"`
		TraderNotes    string             `json:"traderNotes"`
		TraderMemories string             `json:"traderMemories,omitempty"`
		Sentinel       json.RawMessage    `json:"sentinel,omitempty"`
	}
	filterCurrent struct {
		Index       int     `json:"index"`
		Time        string  `json:"time"`
		Signal      string  `json:"signal"`
		Price       float64 `json:"price"`
		BarsAgo     int     `json:"barsAgo"`
		Fresh       bool    `json:"fresh"`
		Timezone    string  `json:"timezone"`
		Close       float64 `json:"close"`
		Trend       string  `json:"trend"`
		Supertrend  float64 `json:"supertrend"`
		Granularity string  `json:"granularity"`
	}
	filterBacktest struct {
		WinRatePct     *float64 `json:"winRatePct"`
		TotalReturnPct float64  `json:"totalReturnPct"`
		Trades         int      `json:"trades"`
	}
	filterCandle struct {
		T string  `json:"t"`
		O float64 `json:"o"`
		H float64 `json:"h"`
		L float64 `json:"l"`
		C float64 `json:"c"`
		V float64 `json:"v"`
	}
	filterVolume struct {
		FlipVolume float64  `json:"flipVolume"`
		Avg20      *float64 `json:"avg20"`
		Ratio      *float64 `json:"ratio"`
	}
	filterPastSignal struct {
		Time       string   `json:"time"`
		Signal     string   `json:"signal"`
		Price      *float64 `json:"price"`
		Verdict    *string  `json:"verdict"`
		OutcomePct *float64 `json:"outcomePct"`
	}
)

// verdictTokens is the engine's verdictMaxTokens: Number(v) when finite and above 0, else 16384. A hand-edited
// settings row can hold the limit as a quoted number.
// shortcut: bool and ParseFloat-only forms ("1_0", "0x1p3") differ from Number; align them if such a row appears.
func verdictTokens(v any) float64 {
	n, ok := v.(float64)
	if s, isText := v.(string); isText {
		var err error
		n, err = strconv.ParseFloat(strings.TrimSpace(s), 64)
		ok = err == nil
	}
	if !ok || math.IsInf(n, 0) || !(n > 0) {
		return 16384
	}
	return n
}

// filterPayload is the engine's buildFilterPayload as JSON text, with local times in in.Location.
func filterPayload(in FlipInput, f indicator.Flip, flips []indicator.Flip, last indicator.STBar, axis *indicator.Axis) (string, error) {
	cs, hm := in.Candles, func(t time.Time) string { return t.In(in.Location).Format("15:04") }
	recent := []filterCandle{}
	for _, c := range cs[max(0, len(cs)-12):] {
		recent = append(recent, filterCandle{hm(c.Time), c.Open, c.High, c.Low, c.Close, c.Volume})
	}
	var sum float64
	win := cs[max(0, len(cs)-21) : len(cs)-1]
	for _, c := range win {
		sum += c.Volume
	}
	volume := filterVolume{FlipVolume: cs[f.Index].Volume}
	if sum != 0 { // an empty or all-zero window has no average
		avg := sum / float64(len(win))
		a, r := indicator.ToFixed(avg, 1), indicator.ToFixed(cs[f.Index].Volume/avg, 2)
		volume.Avg20, volume.Ratio = &a, &r
	}
	var total float64
	for i := range flips[:len(flips)-1] {
		dir := 1.0
		if flips[i].Signal != "buy" {
			dir = -1
		}
		total += indicator.ToFixed(dir*(flips[i+1].Price-flips[i].Price)/flips[i].Price*100, 3)
	}
	if total = indicator.ToFixed(total, 3); total == 0 {
		total = 0 // JSON writes a negative zero as -0, the engine writes 0
	}
	past := []filterPastSignal{}
	for _, s := range in.History {
		past = append(past, filterPastSignal{s.Time.In(in.Location).Format("02/01 15:04"), s.Signal, s.Price, s.Verdict, s.OutcomePct})
	}
	payload := filterBody{
		Current: filterCurrent{Index: f.Index, Time: hm(cs[f.Index].Time), Signal: f.Signal, Price: f.Price,
			BarsAgo: len(cs) - 1 - f.Index, Fresh: true, Timezone: in.Location.String(), Close: cs[len(cs)-1].Close,
			Trend: last.Trend, Supertrend: indicator.ToFixed(last.Value, 4), Granularity: in.Granularity},
		BacktestWindow: filterBacktest{indicator.WinRate(flips), total, len(flips)},
		RecentCandles:  recent, VolumeContext: volume, PastSignals: past, TraderNotes: in.Notes, TraderMemories: in.Memories,
		Sentinel: in.Sentinel,
	}
	if string(payload.Sentinel) == "null" { // the engine sends sentinel || undefined; omitempty drops only empty bytes
		payload.Sentinel = nil
	}
	if axis != nil {
		payload.AxisGate = &axis.Axes
	}
	return engineJSON(payload)
}

// engineJSON writes v as the engine's JSON.stringify does, for structs that hold the fields in the engine's order.
func engineJSON(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // JSON.stringify keeps <, > and & as they are
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return unescapeSeparators(strings.TrimSuffix(b.String(), "\n")), nil
}

// unescapeSeparators writes the line and paragraph separators (U+2028, U+2029) that encoding/json always
// escapes back as characters, as JSON.stringify leaves them. It steps over each escape pair, so an escaped
// backslash followed by the text "u2028" stays text.
func unescapeSeparators(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch rest := s[i:]; {
		case s[i] != '\\' || len(rest) == 1:
			b.WriteByte(s[i])
		case strings.HasPrefix(rest, "\\u2028"):
			b.WriteRune(0x2028)
			i += 5
		case strings.HasPrefix(rest, "\\u2029"):
			b.WriteRune(0x2029)
			i += 5
		default:
			b.WriteString(rest[:2])
			i++
		}
	}
	return b.String()
}

// askVerdict asks the primary, then the fallback with whatever remains of one shared limit, and reads each reply
// with parse. The call site labels the spend rows. It returns the verdict object, the provider that produced it
// and the primary's model.
func askVerdict(ctx context.Context, site string, ps []FilterProvider, system, user string, tokens float64,
	parse func(string) (map[string]any, error)) (map[string]any, string, string, error) {
	deadline := time.Now().Add(filterLimit)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d // the fallback floor then measures what the caller leaves
	}
	ctx = WithCall(ctx, site, 0)
	ask := func(p FilterProvider) (map[string]any, string, error) {
		c, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		msg, u, err := p.Chat.Chat(c, map[string]any{
			"messages":              []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": user}},
			"max_completion_tokens": tokens, "response_format": map[string]any{"type": "json_object"}, "temperature": 0,
		})
		if err != nil {
			return nil, u.Model, engineError(err)
		}
		v, err := parse(contentOf(msg))
		return v, u.Model, err
	}
	v, model, err := ask(ps[0])
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return nil, "", model, ctx.Err() // the caller is gone, so no fallback request is spent
	}
	// A billed reply whose spend went unrecorded asks no second paid provider while recording fails.
	if err == nil || len(ps) < 2 || time.Until(deadline) < fallbackFloor || IsSpendUnrecorded(err) {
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
		// shortcut: an empty reply cut off by the token limit reads as no answer, because the gateway reports
		// finish_reason only for chat; report it for alert_filter when the cut off label matters.
		return nil, errors.New("no verdict JSON in provider output")
	}
	v = nil
	err := json.Unmarshal([]byte(m), &v)
	return v, err
}

// jsSlice cuts s to n UTF-16 code units, as String.prototype.slice(0, n) does.
func jsSlice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}
