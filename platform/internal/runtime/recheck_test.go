package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
)

func bars(closes ...float64) []RecheckBar {
	out := make([]RecheckBar, len(closes))
	for i, c := range closes {
		out[i] = RecheckBar{Time: time.Date(2026, 10, 6, 8, 5*i, 0, 0, time.UTC), Open: c, High: c, Low: c, Close: c}
	}
	return out
}

func TestExcursionSince(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	long := make([]float64, 200000) // a single pass: no recursion or argument limit on a long-lived flip
	for i := range long {
		long[i] = 100 + float64(i%7) - 3 // closes 97 to 103; the last one is 99
	}
	for _, tc := range []struct {
		name  string
		dir   float64
		entry *float64
		bars  []RecheckBar
		want  *Excursion
	}{
		{"buy", 1, p(100), bars(100, 103, 98, 101), &Excursion{1, 3, -2}},
		{"sell", -1, p(100), bars(100, 103, 98, 101), &Excursion{-1, 2, -3}},
		{"rounds to 4 decimals", 1, p(3), bars(3.0001, 3.00001), &Excursion{0.0003, 0.0033, 0.0003}},
		{"negative zero writes as zero", -1, p(3), bars(3.000001), &Excursion{0, 0, 0}},
		{"one bar", 1, p(80), bars(80), &Excursion{0, 0, 0}},
		{"long history", 1, p(100), bars(long...), &Excursion{-1, 3, -3}},
		{"no price", 1, nil, bars(1), nil},
		{"zero price", 1, p(0), bars(1), nil},
		{"no bars", 1, p(100), nil, nil},
	} {
		got := ExcursionSince(tc.dir, tc.entry, tc.bars)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
		// DeepEqual counts -0 equal to 0, and JSON writes -0 where the engine writes 0.
		if b, _ := json.Marshal(got); strings.Contains(string(b), ":-0,") || strings.Contains(string(b), ":-0}") {
			t.Errorf("%s: a negative zero stayed: %s", tc.name, b)
		}
	}
}

func TestParseRecheck(t *testing.T) {
	for _, tc := range []struct{ name, out, verdict, reason, err string }{
		{"valid", `{"verdict":"valid","reason":"holds"}`, "valid", "holds", ""},
		{"played-out", `{"verdict":"played-out","reason":"done"}`, "played-out", "done", ""},
		{"invalidated", `{"verdict":"invalidated","reason":"broke"}`, "invalidated", "broke", ""},
		{"regex form", `Here {"verdict": "valid", "reason": "ok"} end`, "valid", "ok", ""},
		{"trims the engine's white space", "{\"verdict\":\"valid\",\"reason\":\"\\ufeff\\u2028 ok \\t\"}", "valid", "ok", ""},
		{"keeps a next-line character", `{"verdict":"valid","reason":"ok\u0085"}`, "valid", "ok\u0085", ""},
		{"cuts to 90 units", `{"verdict":"valid","reason":"` + strings.Repeat("a", 89) + `😀"}`, "valid", strings.Repeat("a", 89) + "\ufffd", ""},
		{"unknown verdict", `{"verdict":"maybe","reason":"x"}`, "", "", `invalid recheck verdict "maybe"`},
		{"number verdict", `{"verdict":1.5,"reason":"x"}`, "", "", `invalid recheck verdict "1.5"`},
		{"bool verdict", `{"verdict":true,"reason":"x"}`, "", "", `invalid recheck verdict "true"`},
		{"null verdict", `{"verdict":null,"reason":"x"}`, "", "", `invalid recheck verdict "null"`},
		{"object verdict", `{"verdict":{},"reason":"x"}`, "", "", "no recheck verdict JSON in provider output"},
		{"first match without a verdict key", `x {"reason":"y","note":"verdict"} {"verdict":"valid","reason":"z"}`, "", "", `invalid recheck verdict "undefined"`},
		{"missing reason", `{"verdict":"valid"}`, "", "", `invalid recheck verdict "valid" (missing reason)`},
		{"null reason", `{"verdict":"valid","reason":null}`, "", "", `invalid recheck verdict "valid" (missing reason)`},
		{"non-string reason", `{"verdict":"valid","reason":5}`, "", "", `invalid recheck verdict "valid"`},
		{"blank reason", `{"verdict":"valid","reason":"  "}`, "", "", `invalid recheck verdict "valid"`},
		{"no JSON", "I cannot tell.", "", "", "no recheck verdict JSON in provider output"},
	} {
		v, err := parseRecheck(tc.out)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("%s: got %v %v, want %q", tc.name, v, err, tc.err)
			}
			continue
		}
		if err != nil || v["verdict"] != tc.verdict || v["reason"] != tc.reason {
			t.Errorf("%s: got %v %v", tc.name, v, err)
		}
	}
	// A template literal of an object field reads as [object Object], and of an absent one as undefined.
	if got := jsText(map[string]any{"verdict": map[string]any{}}, "verdict"); got != "[object Object]" {
		t.Error(got)
	}
	if got := jsText(map[string]any{}, "verdict"); got != "undefined" {
		t.Error(got)
	}
}

func recheckInput(t *testing.T, ps ...FilterProvider) RecheckInput {
	price := 79.0
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return RecheckInput{Flip: alert.Signal{Time: time.Date(2026, 10, 6, 8, 0, 0, 0, time.UTC), Signal: "buy", Price: &price},
		Bars: bars(79, 80), Location: zone, System: "sys", PromptVersion: 3, Providers: ps}
}

func TestRecheckRequest(t *testing.T) {
	var req map[string]any
	var site string
	in := recheckInput(t, FilterProvider{"a", chatFunc(func(ctx context.Context, r map[string]any) (map[string]any, usage, error) {
		req, site = r, func() string { s, _ := CallFrom(ctx); return s }()
		return map[string]any{"content": `{"verdict":"played-out","reason":"done"}`}, usage{}, nil
	})})
	in.Settings = map[string]any{"filterMaxCompletionTokens": 2048.0}
	v, err := Recheck(t.Context(), in)
	if err != nil || v != (RecheckVerdict{"played-out", "done", "3"}) {
		t.Fatalf("%+v %v", v, err)
	}
	// The verdict is pinned to temperature 0 and labelled as a recheck in the spend rows.
	if req["temperature"] != 0 || req["max_completion_tokens"] != 2048.0 || site != "recheck" ||
		!reflect.DeepEqual(req["response_format"], map[string]any{"type": "json_object"}) {
		t.Fatalf("request %v, call site %q", req, site)
	}
	if _, err := Recheck(t.Context(), recheckInput(t)); err == nil || err.Error() != "no LLM provider configured" {
		t.Fatal(err)
	}
	in.Location = nil
	if _, err := Recheck(t.Context(), in); err == nil || err.Error() != "recheck input has no location" {
		t.Fatal(err)
	}
}

func TestRecheckFallback(t *testing.T) {
	floor := fallbackFloor
	t.Cleanup(func() { fallbackFloor = floor })
	reason := strings.Repeat("r", 76) + " x" // 78 units, so the cut at 90 ends after "[fallback: "
	fallbacks := 0
	in := recheckInput(t, FilterProvider{"a", failing(errors.New("down"))}, FilterProvider{"b", chatFunc(func(context.Context, map[string]any) (map[string]any, usage, error) {
		fallbacks++
		return map[string]any{"content": `{"verdict":"valid","reason":"` + reason + `"}`}, usage{}, nil
	})})
	// The fallback tag is cut to 90 units after a space; the route answers with it and stores the trimmed text.
	v, err := Recheck(t.Context(), in)
	if want := reason + " [fallback:"; err != nil || v.Reason != want+" " || v.StoredReason() != want || fallbacks != 1 {
		t.Fatalf("%q %q %v", v.Reason, v.StoredReason(), err)
	}
	// The primary used all but the floor of the shared limit, so its error stands and no fallback is asked.
	fallbackFloor = 2 * filterLimit
	if _, err = Recheck(t.Context(), in); err == nil || err.Error() != "down" || fallbacks != 1 {
		t.Fatalf("%v, %d fallbacks", err, fallbacks)
	}
	fallbackFloor = floor
	in.Providers[1].Chat = replying("no json")
	// The engine's classifier has no label for the recheck text, so its first 24 units follow.
	if _, err = Recheck(t.Context(), in); err == nil || err.Error() != "both failed (a+b) [other]: no recheck verdict JSON " {
		t.Fatal(err)
	}
}
