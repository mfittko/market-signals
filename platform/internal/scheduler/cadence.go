// Package scheduler runs the per-granularity decision cycle: the Node keep-fresh cadence, a stored cursor per
// granularity, a deadline per cycle and hooks that fail alone.
package scheduler

import (
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

// barShape is the Node granularityMs rule, looser than domain.GranularityDuration: it also takes M0 and M05.
var barShape = regexp.MustCompile(`^([MH])(\d+)$`)

// maxCadence is the largest cadence in minutes whose time.Duration does not overflow.
const maxCadence = math.MaxInt64 / int64(time.Minute)

// Cadence is the cycle length in minutes of gran: cycleMinutes[gran] when JavaScript Number makes it an integer of
// 1..maxCadence, else the bar length in minutes clamped to 1..5. An unknown granularity has a 5 minute bar.
func Cadence(vals map[string]any, gran string) int {
	m, _ := vals["cycleMinutes"].(map[string]any)
	if n, ok := jsNumber(m[gran]); ok && n >= 1 && n <= float64(maxCadence) && n == math.Trunc(n) {
		return int(n)
	}
	b := barShape.FindStringSubmatch(gran)
	if b == nil {
		return 5
	}
	k, err := strconv.Atoi(b[2])
	if err != nil || (b[1] == "H" && k > 0) { // too long to parse, or at least an hour: clamps to 5
		return 5
	}
	return max(1, min(5, k))
}

// jsNumber is JavaScript Number for the JSON values a setting holds. ok is false only for bool false, a string that
// ParseFloat rejects, or a value that is not a number, bool or string; Cadence rejects 0, NaN and out-of-range numbers.
// shortcut: no "0x5", "0o5", "0b101" or one-element array coercion, and ParseFloat accepts digit separators ("1_0")
// and hex floats ("0x1p3") that Number rejects. The settings schema rejects string cycleMinutes on write, so only a
// legacy or directly written row reaches these; align them if such a row appears.
func jsNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case bool:
		return 1, x
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

// Bucket is floor(epoch ms / n minutes), the Node cycleBucketFor.
func Bucket(now time.Time, n int) int64 {
	return now.UnixMilli() / (int64(n) * 60000)
}

// InPhase is the first whole minute of bucket b whose UTC minute of the hour m meets m % n == 1 % n. The bool is
// false when the bucket holds no such minute; Node never runs that bucket.
func InPhase(b int64, n int) (time.Time, bool) {
	start := b * int64(n)
	// The minute of the hour repeats every 60 minutes, so later minutes of a long bucket add nothing.
	for i := range int64(min(n, 60)) {
		if int((start+i)%60)%n == 1%n {
			return time.Unix((start+i)*60, 0).UTC(), true
		}
	}
	return time.Time{}, false
}

// Granularities is the sorted distinct granularities of the watched pairs. Bot keys add none.
func Granularities(vals map[string]any) []string {
	set := map[string]bool{}
	for _, p := range watched(vals) {
		set[p[1]] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// Watched is the sorted distinct instruments of the watchers whose granularity is gran.
func Watched(vals map[string]any, gran string) []string {
	set := map[string]bool{}
	for _, p := range watched(vals) {
		if p[1] == gran {
			set[p[0]] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// watched is the instrument and trimmed granularity of each watcher pair that has an instrument. When no pair has
// one, it is the settings instrument and granularity (defaults BCO/USD and M5), as Node parseWatchers.
func watched(vals map[string]any) [][2]string {
	w, _ := vals["watchers"].(string)
	var out [][2]string
	for p := range settings.PairSet(w) {
		if inst, gran, _ := strings.Cut(p, "|"); inst != "" {
			gran, _, _ = strings.Cut(gran, "|") // Node takes the second part of "A|M5|x"
			out = append(out, [2]string{inst, strings.TrimSpace(gran)})
		}
	}
	if len(out) == 0 {
		inst, gran := "BCO/USD", "M5"
		if s, ok := vals["instrument"].(string); ok {
			inst = s
		}
		if s, ok := vals["granularity"].(string); ok {
			gran = s
		}
		out = append(out, [2]string{inst, gran})
	}
	return out
}
