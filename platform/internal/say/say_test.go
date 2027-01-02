package say

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// pushFormats lists every format the push producers pass to Format in this slice. A new producer or a changed English
// format needs its entry in the catalogue and in this list.
var pushFormats = []string{
	"UP", "DOWN", "BUY", "SELL", "buy", "sell", "flip", "impulse", "high", "low", "bull", "bear",
	"keep", "watch", "retire", "too early", "open chart", "open console", "[low-confidence]",
	"first close above the 5-day average", "close of the 10th bar", "catastrophe stop",
	"%s %s volume impulse %s @ %s — 2 bars >=%sx avg volume (last %sx), %s",
	"%s regime", "ADX %.1f", "VWAP %+.2f ATR", "RSI %.1f",
	"%.2f ATR below day high", "%.2f ATR above day low", "invalidation %s",
	"%s %s %s @ %s — flip %s, win rate %s%%%s%s",
	"%s %s @ %s: %s", "%s confirmed", "20-bar %s on %.1fx volume", "%s intact",
	"pullback held the supertrend line %s", "%s again", "%s reversal",
	"%s %s %s of %s UTC invalidated, %.2f ATR beyond %s", "%s exhausted", "two quiet inside bars, RSI %.1f",
	"%s %s alert rule %d fired at close %s",
	"bot halted — equity %.2f, all positions closed", "bot halted — drawdown %.1f%% (equity %.2f)",
	"%s %s paused: closed trades lost %.2f, limit %.2f. Open positions keep their stop and target.",
	"The Alpaca test account differs from our record. No new order leaves. Look at both sides, disconnect, and connect a new test account.",
	"%s swing setup: LONG\nEntry: open of the next daily bar, %s\nExit: first close above the 5-day average, else the close of the 10th bar\nCatastrophe stop: %.1f points below the entry",
	"%s swing closed: %s\nTrading days held: %d\nResult: %+.2f%% before costs, %+.2f%% after costs",
	"Weekly strategy review: %d keep, %d watch, %d retire, %d too early",
	"\n%s v%d: %s, now %s",
}

func checkCatalogue(cat map[string][]string, required []string) []string {
	var faults []string
	req := map[string]bool{}
	for _, key := range required {
		req[key] = true
		tr, ok := cat[key]
		if !ok {
			faults = append(faults, fmt.Sprintf("%q has no entry", key))
			continue
		}
		if len(tr) != 3 {
			faults = append(faults, fmt.Sprintf("%q has %d of 3 translations", key, len(tr)))
			continue
		}
		wantPieces, ok := parse(key)
		wantVerbs := tokensOf(wantPieces)
		for i, text := range tr {
			pieces, parsed := parse(text)
			if strings.TrimSpace(text) == "" {
				faults = append(faults, fmt.Sprintf("%q translation %d is empty", key, i))
			} else if !ok || !parsed || !slices.Equal(tokensOf(pieces), wantVerbs) {
				faults = append(faults, fmt.Sprintf("%q translation %d has other values in its format", key, i))
			}
		}
	}
	for key := range cat {
		if !req[key] {
			faults = append(faults, fmt.Sprintf("%q is unused", key))
		}
	}
	slices.Sort(faults)
	return faults
}

func TestFormat(t *testing.T) {
	key := "n=%d x=%.2f"
	added := map[string][]string{
		key:                      {"n=%d x=%.2f", "n=%d x=%.2f", "n=%d x=%.2f"},
		"plain":                  {"plain", "plain", "plain"},
		"%+.2f%%":                {"%+.2f%%", "%+.2f%%", "%+.2f%%"},
		"%.2f":                   {"%.2f", "%.2f", "%.2f"},
		"%d":                     {"%d", "%d", "%d"},
		"%s":                     {"%s", "%s", "%s"},
		"missing translation %s": {"solo %s"},
		"empty translation %s":   {"", "", ""},
		"different verbs %s":     {"mauvais %d", "falsch %d", "mal %d"},
	}
	for k, v := range added {
		catalogue[k] = v
	}
	defer func() {
		for k := range added {
			delete(catalogue, k)
		}
	}()

	for _, c := range []struct {
		name, lang, format string
		args               []any
		want               string
	}{
		{"English empty", "", key, []any{1234, 12.3}, "n=1234 x=12.30"},
		{"English unknown", "it", key, []any{1234, 12.3}, "n=1234 x=12.30"},
		{"Spanish", "es", key, []any{1234, 12.3}, "n=1.234 x=12,30"},
		{"German", "de", key, []any{1234, 12.3}, "n=1.234 x=12,30"},
		{"French", "fr", key, []any{1234, 12.3}, "n=1\u202f234 x=12,30"},
		{"float sign and percent", "de", "%+.2f%%", []any{2.0}, "+2,00%"},
		{"negative float", "es", "%.2f", []any{-1234.5}, "-1.234,50"},
		{"integer grouping", "fr", "%d", []any{1234}, "1\u202f234"},
		{"text number keeps point", "de", "%s", []any{"12.30"}, "12.30"},
		{"no entry falls back", "de", "missing %s", []any{"x"}, "missing x"},
		{"incomplete falls back", "de", "missing translation %s", []any{"x"}, "missing translation x"},
		{"empty falls back", "de", "empty translation %s", []any{"x"}, "empty translation x"},
		{"other verbs fall back", "de", "different verbs %s", []any{"x"}, "different verbs x"},
		{"extra arg never panics", "de", "plain", []any{1}, "plain%!(EXTRA int=1)"},
	} {
		if got := Format(c.lang, c.format, c.args...); got != c.want {
			t.Errorf("%s: Format(%q, %q, %v) = %q, want %q", c.name, c.lang, c.format, c.args, got, c.want)
		}
	}
}

func TestLanguage(t *testing.T) {
	for _, c := range []struct {
		name   string
		values map[string]any
		want   string
	}{
		{"nil values", nil, ""},
		{"missing", map[string]any{}, ""},
		{"empty", map[string]any{"language": ""}, ""},
		{"Spanish", map[string]any{"language": "es"}, "es"},
		{"German", map[string]any{"language": "de"}, "de"},
		{"French", map[string]any{"language": "fr"}, "fr"},
		{"unknown", map[string]any{"language": "it"}, ""},
		{"upper case", map[string]any{"language": "DE"}, ""},
		{"not a string", map[string]any{"language": true}, ""},
	} {
		if got := Language(c.values); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCatalogueWrongExamples(t *testing.T) {
	good := []string{"uno %s", "eins %s", "un %s"}
	for _, c := range []struct {
		name string
		cat  map[string][]string
		want string
	}{
		{"missing entry", map[string][]string{}, `"key %s" has no entry`},
		{"changed key", map[string][]string{"changed %s": good}, `"key %s" has no entry`},
		{"incomplete", map[string][]string{"key %s": {"uno %s", "eins %s"}}, `"key %s" has 2 of 3 translations`},
		{"empty translation", map[string][]string{"key %s": {"uno %s", " ", "un %s"}}, `"key %s" translation 1 is empty`},
		{"different verbs", map[string][]string{"key %s": {"uno %d", "eins %s", "un %s"}}, `"key %s" translation 0 has other values in its format`},
		{"no fault", map[string][]string{"key %s": good}, ""},
	} {
		faults := checkCatalogue(c.cat, []string{"key %s"})
		if c.want == "" {
			if len(faults) != 0 {
				t.Errorf("%s: got %v, want no fault", c.name, faults)
			}
		} else if len(faults) == 0 || !strings.Contains(strings.Join(faults, "\n"), c.want) {
			t.Errorf("%s: got %v, want a fault that contains %q", c.name, faults, c.want)
		}
	}
}

func TestCatalogueMatchesPushFormats(t *testing.T) {
	if faults := checkCatalogue(catalogue, pushFormats); len(faults) > 0 {
		t.Fatalf("catalogue faults:\n%s", strings.Join(faults, "\n"))
	}
}
