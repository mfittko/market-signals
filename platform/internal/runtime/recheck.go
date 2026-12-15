package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

var (
	recheckVerdicts = []string{"valid", "played-out", "invalidated"}
	recheckJSON     = regexp.MustCompile(`\{[^{}]*"verdict"[^{}]*\}`)
)

// RecheckBar is one stored bar at or after the flip. Volume is nil when the row stores none.
type RecheckBar struct {
	Time                   time.Time
	Open, High, Low, Close float64
	Volume                 *float64
}

// RecheckInput is one recorded flip and the stored context the recheck gate judges it against.
type RecheckInput struct {
	Flip alert.Signal    // Time, Signal and Price are read
	Bars []RecheckBar    // the stored bars from the flip time on, oldest first
	Axes json.RawMessage // the axes of the flip's recorded snapshot; nil without one
	// Location must be a named IANA zone such as Europe/Berlin, because the payload reports its name as the timezone.
	Location      *time.Location
	System        string           // the recheck gate prompt of prompt.List
	PromptVersion any              // the gate's prompt version
	Settings      map[string]any   // filterMaxCompletionTokens
	Providers     []FilterProvider // primary, then an optional fallback
}

// Excursion is the direction-adjusted move of each close since the entry, in percent of the entry price.
type Excursion struct {
	CurrentPct      float64 `json:"currentPct"`
	MaxFavorablePct float64 `json:"maxFavorablePct"`
	MaxAdversePct   float64 `json:"maxAdversePct"`
}

// RecheckVerdict is the gate's answer. Reason is the reply text that the route returns.
type RecheckVerdict struct {
	Verdict, Reason, PromptVersion string
}

// StoredReason is the reason the rechecks row keeps. The engine trims it once more at the store, so a reply or a
// fallback tag cut to 90 units after a space keeps no trailing space there.
func (v RecheckVerdict) StoredReason() string { return strings.TrimFunc(v.Reason, jsSpace) }

// The recheck payload types hold the fields in the order of the engine's recheckSignal payload.
type (
	recheckBody struct {
		Flip       recheckFlip     `json:"flip"`
		Axes       json.RawMessage `json:"axisSnapshotAtFlip"`
		PriceSince []recheckCandle `json:"priceSince"`
		Excursion  *Excursion      `json:"excursion"`
	}
	recheckFlip struct {
		Time     string   `json:"time"`
		Timezone string   `json:"timezone"`
		Side     string   `json:"side"`
		Price    *float64 `json:"price"`
	}
	recheckCandle struct {
		T string   `json:"t"`
		O float64  `json:"o"`
		H float64  `json:"h"`
		L float64  `json:"l"`
		C float64  `json:"c"`
		V *float64 `json:"v"`
	}
)

// ExcursionSince is the engine's excursionSince: the current, best and worst direction-adjusted close since the
// entry, rounded to 4 decimals. dir is 1 for a buy and -1 for a sell. It is nil without an entry price or bars.
func ExcursionSince(dir float64, entry *float64, bars []RecheckBar) *Excursion {
	if entry == nil || *entry == 0 || len(bars) == 0 {
		return nil
	}
	var cur, best, worst float64
	for i, b := range bars {
		cur = dir * (b.Close - *entry) / *entry * 100
		if i == 0 || cur > best {
			best = cur
		}
		if i == 0 || cur < worst {
			worst = cur
		}
	}
	round := func(v float64) float64 {
		if v = indicator.ToFixed(v, 4); v == 0 {
			return 0 // JSON writes a negative zero as -0, the engine writes 0
		}
		return v
	}
	return &Excursion{round(cur), round(best), round(worst)}
}

// Recheck asks the recheck gate whether a recorded flip is still valid, played out or invalidated. It shares the
// filter's providers, fallback and 90-second limit and pins temperature 0. It stores nothing.
func Recheck(ctx context.Context, in RecheckInput) (RecheckVerdict, error) {
	if len(in.Providers) == 0 {
		return RecheckVerdict{}, errors.New("no LLM provider configured")
	}
	if in.Location == nil {
		return RecheckVerdict{}, errors.New("recheck input has no location")
	}
	dir := -1.0
	if in.Flip.Signal == "buy" {
		dir = 1
	}
	since := []recheckCandle{}
	for _, b := range in.Bars[max(0, len(in.Bars)-60):] {
		since = append(since, recheckCandle{b.Time.In(in.Location).Format("15:04"), b.Open, b.High, b.Low, b.Close, b.Volume})
	}
	axes := in.Axes
	if len(axes) == 0 {
		axes = json.RawMessage("null")
	}
	user, err := engineJSON(recheckBody{
		Flip: recheckFlip{in.Flip.Time.In(in.Location).Format("02/01 15:04"), in.Location.String(), in.Flip.Signal, in.Flip.Price},
		Axes: axes, PriceSince: since, Excursion: ExcursionSince(dir, in.Flip.Price, in.Bars),
	})
	if err != nil {
		return RecheckVerdict{}, err
	}
	v, producer, _, err := askVerdict(ctx, "recheck", in.Providers, in.System, user, verdictTokens(in.Settings["filterMaxCompletionTokens"]), parseRecheck)
	if err != nil {
		return RecheckVerdict{}, err
	}
	reason := v["reason"].(string)
	if producer != in.Providers[0].Name {
		reason = jsSlice(reason+" [fallback: "+producer+"]", 90)
	}
	return RecheckVerdict{v["verdict"].(string), reason, fmt.Sprint(in.PromptVersion)}, nil
}

// parseRecheck reads a whole JSON verdict first, then the first flat object that names "verdict". A verdict outside
// the three names or a missing, empty or non-string reason is an error.
func parseRecheck(out string) (map[string]any, error) {
	var whole map[string]any
	if json.Unmarshal([]byte(out), &whole) == nil {
		if v, ok := normalizeRecheck(whole); ok {
			return v, nil
		}
	}
	m := recheckJSON.FindString(out)
	if m == "" {
		// shortcut: an empty reply yields this text where Node names finish_reason and filterMaxCompletionTokens; report it when the cut off label matters.
		return nil, errors.New("no recheck verdict JSON in provider output")
	}
	var parsed map[string]any
	// shortcut: a malformed match fails with Go's syntax error text, not JSON.parse's; match it if the text matters.
	if err := json.Unmarshal([]byte(m), &parsed); err != nil {
		return nil, err
	}
	if v, ok := normalizeRecheck(parsed); ok {
		return v, nil
	}
	missing := ""
	if parsed["reason"] == nil {
		missing = " (missing reason)"
	}
	return nil, fmt.Errorf(`invalid recheck verdict "%s"%s`, jsText(parsed, "verdict"), missing)
}

// normalizeRecheck is the engine's normalizeRecheckVerdict: a known verdict and a reason trimmed and cut to 90.
func normalizeRecheck(v map[string]any) (map[string]any, bool) {
	verdict, _ := v["verdict"].(string)
	reason, _ := v["reason"].(string)
	reason = jsSlice(strings.TrimFunc(reason, jsSpace), 90)
	if !slices.Contains(recheckVerdicts, verdict) || reason == "" {
		return nil, false
	}
	return map[string]any{"verdict": verdict, "reason": reason}, true
}

// jsSpace is the set String.prototype.trim removes: Go's white space without U+0085, plus U+FEFF.
func jsSpace(r rune) bool { return r == 0xFEFF || (r != 0x85 && unicode.IsSpace(r)) }

// jsText is the text a template literal gives the field k of a parsed JSON object.
// shortcut: an array field reads as [object Object]; join it like JavaScript if a provider ever sends one.
func jsText(v map[string]any, k string) string {
	x, ok := v[k]
	switch x := x.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		b, _ := json.Marshal(x)
		return string(b)
	case nil:
		if !ok {
			return "undefined"
		}
		return "null"
	}
	return "[object Object]"
}
