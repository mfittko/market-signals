package scheduler

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/golden"
)

func TestGoldenCadence(t *testing.T) {
	data, err := os.ReadFile("../../../test/golden/cadence.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := golden.Decode(data, "cadence")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range f.Cases {
		names = append(names, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			var in struct {
				Settings    map[string]any
				Granularity string
				Now         time.Time
			}
			if err := json.Unmarshal(c.Input, &in); err != nil {
				t.Fatal(err)
			}
			n := Cadence(in.Settings, in.Granularity)
			b := Bucket(in.Now, n)
			got := map[string]any{"minutes": n, "bucket": b, "firstDue": nil}
			if due, ok := InPhase(b, n); ok {
				got["firstDue"] = due.Format("2006-01-02T15:04:05.000Z07:00")
			}
			if err := golden.Match(got, c.Expected); err != nil {
				t.Fatal(err)
			}
		})
	}
	if !slices.Equal(names, []string{"M1", "five-minute clamp", "across the hour", "no due minute"}) {
		t.Fatalf("unexpected cadence cases %v", names)
	}
}

// The Node sources these rows port: cycleCadenceMinutes, cycleBucketFor and isCycleDue in scripts/keep-fresh.mjs:38-46,
// the watcher granularities and due filter in scripts/keep-fresh.mjs:206-217, granularityMs in scripts/supertrend.mjs:1730-1733, and the
// watcher fallback in scripts/supertrend.mjs:1858 and :1895-1901.

func TestCadenceMatchesNode(t *testing.T) {
	cycle := func(gran string, v any) map[string]any {
		return map[string]any{"cycleMinutes": map[string]any{gran: v}}
	}
	for _, c := range []struct {
		name string
		vals map[string]any
		gran string
		want int
	}{
		{"M1 bar", nil, "M1", 1},
		{"M5 bar", nil, "M5", 5},
		{"M15 clamps to 5", nil, "M15", 5},
		{"H1 clamps to 5", nil, "H1", 5},
		{"D is unknown, a 5 minute bar", nil, "D", 5},
		{"M0 clamps to 1", nil, "M0", 1},
		{"overlong M digits clamp to 5", nil, "M99999999999999999999", 5},
		{"override 7", cycle("M15", 7.0), "M15", 7},
		{"override 0 is the default", cycle("M15", 0.0), "M15", 5},
		{"override -1 is the default", cycle("M15", -1.0), "M15", 5},
		{"override 2.5 is the default", cycle("M15", 2.5), "M15", 5},
		{"override null is the default", cycle("M15", nil), "M15", 5},
		{"override false is the default", cycle("M15", false), "M15", 5},
		{"override \"\" is the default", cycle("M15", ""), "M15", 5},
		{"numeric string \"5\"", cycle("M1", "5"), "M1", 5},
		{"true is 1", cycle("M15", true), "M15", 1},
		{"override above the Duration range is the default", cycle("M15", float64(maxCadence+1)), "M15", 5},
		{"another granularity's override", cycle("M5", 7.0), "M15", 5},
	} {
		if got := Cadence(c.vals, c.gran); got != c.want {
			t.Errorf("%s: Cadence(%v, %s) = %d, want %d", c.name, c.vals, c.gran, got, c.want)
		}
	}
}

func TestBucketAndInPhaseMatchNode(t *testing.T) {
	at := func(day, h, m, s int) time.Time { return time.Date(2026, 12, day, h, m, s, 0, time.UTC) }
	none := time.Time{}
	for _, c := range []struct {
		n       int
		now     time.Time
		start   time.Time // the bucket's first minute
		inPhase time.Time // zero means the bucket has no in-phase minute
	}{
		{1, at(6, 12, 59, 5), at(6, 12, 59, 0), at(6, 12, 59, 0)},
		{1, at(6, 13, 0, 5), at(6, 13, 0, 0), at(6, 13, 0, 0)},
		{3, at(6, 12, 59, 5), at(6, 12, 57, 0), at(6, 12, 58, 0)},
		{3, at(6, 13, 1, 5), at(6, 13, 0, 0), at(6, 13, 1, 0)},
		{5, at(6, 12, 58, 5), at(6, 12, 55, 0), at(6, 12, 56, 0)},
		{5, at(6, 13, 0, 5), at(6, 13, 0, 0), at(6, 13, 1, 0)},
		// 12:00 is epoch minute 29942640, a multiple of 7.
		{7, at(6, 12, 0, 30), at(6, 12, 0, 0), at(6, 12, 1, 0)},
		// 12:56 to 13:02: minute 57 meets 57 % 7 == 1 before 13:01 does.
		{7, at(6, 13, 1, 5), at(6, 12, 56, 0), at(6, 12, 57, 0)},
		// 12:00 is 22 minutes into its 59 minute bucket, which starts at 11:38.
		{59, at(6, 12, 0, 5), at(6, 11, 38, 0), at(6, 12, 1, 0)},
		{59, at(6, 12, 40, 0), at(6, 12, 37, 0), at(6, 13, 1, 0)},
		// 23:02 to 00:00 skips minute 1, so Node never runs this bucket.
		{59, at(7, 23, 30, 0), at(7, 23, 2, 0), none},
		{120, at(6, 13, 30, 0), at(6, 12, 0, 0), at(6, 12, 1, 0)},
		{120, at(6, 11, 59, 59), at(6, 10, 0, 0), at(6, 10, 1, 0)},
	} {
		b := Bucket(c.now, c.n)
		if got := time.Unix(b*int64(c.n)*60, 0).UTC(); !got.Equal(c.start) {
			t.Errorf("n %d at %s: bucket %d starts %s, want %s", c.n, c.now.Format(time.TimeOnly), b, got, c.start)
		}
		got, ok := InPhase(b, c.n)
		if ok != !c.inPhase.IsZero() || !got.Equal(c.inPhase) {
			t.Errorf("n %d at %s: InPhase = %s %v, want %s", c.n, c.now.Format(time.TimeOnly), got, ok, c.inPhase)
		}
	}
	// floor(nowMs / (n * 60000)) on the raw epoch milliseconds.
	if b := Bucket(at(6, 12, 0, 30), 7); b != 4277520 {
		t.Errorf("Bucket(12:00:30, 7) = %d, want 4277520", b)
	}
}

func TestGranularitiesMatchNode(t *testing.T) {
	bots := map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}}
	for _, c := range []struct {
		name string
		vals map[string]any
		want []string
	}{
		{"distinct watcher granularities, sorted, a bare symbol is M5",
			map[string]any{"watchers": "WTICO/USD|M5, XAU/USD|M15, BCO/USD|M5, SPX"}, []string{"M15", "M5"}},
		{"a watcher with no instrument is dropped", map[string]any{"watchers": " |H4, WTICO/USD|M1"}, []string{"M1"}},
		{"a third part is ignored", map[string]any{"watchers": "WTICO/USD| M1 |x"}, []string{"M1"}},
		{"empty watchers with a settings granularity", map[string]any{"watchers": "", "granularity": "H1"}, []string{"H1"}},
		{"empty watchers without a settings granularity", map[string]any{"watchers": " , "}, []string{"M5"}},
		{"no settings", nil, []string{"M5"}},
		{"a bot pair adds nothing to watchers", map[string]any{"watchers": "WTICO/USD|M5", "bot": bots}, []string{"M5"}},
		{"a bot-only pair adds nothing", map[string]any{"bot": bots}, []string{"M5"}},
	} {
		if got := Granularities(c.vals); !slices.Equal(got, c.want) {
			t.Errorf("%s: Granularities = %v, want %v", c.name, got, c.want)
		}
	}
}

// The pairs of Alpaca have an own list. An older store can hold a pair that has no signals, which starts no cycle.
func TestThePairsOfAlpacaAreNotAmongThoseOfOanda(t *testing.T) {
	vals := map[string]any{"watchers": "ALP/SPY|M5,ALP/AAPL|M30,ALP/QQQ|H1,ALA/SPY|H4,alp/qqq|M15,WTICO/USD|M5,ALP/USO|M1"}
	if got := Watched(vals, "M5"); !slices.Equal(got, []string{"WTICO/USD"}) {
		t.Errorf("Watched M5 = %v", got)
	}
	if got := WatchedAlpaca(vals, "M5"); !slices.Equal(got, []string{"ALP/SPY"}) {
		t.Errorf("WatchedAlpaca M5 = %v", got)
	}
	for gran, want := range map[string][]string{"M1": nil, "M5": {"ALP/SPY"}, "M30": {"ALP/AAPL"}, "H1": nil, "H4": nil} {
		if got := AlpacaBots(vals, gran); !slices.Equal(got, want) {
			t.Errorf("AlpacaBots %s = %v, want %v", gran, got, want)
		}
	}
	if got := Granularities(vals); !slices.Equal(got, []string{"M1", "M30", "M5"}) {
		t.Errorf("Granularities = %v", got)
	}
	if got := Granularities(map[string]any{"instrument": "ALA/SPY"}); len(got) != 0 {
		t.Errorf("Granularities of the default pair = %v", got)
	}
}

func TestWatchedReadsGranularitiesPairs(t *testing.T) {
	vals := map[string]any{"watchers": "WTICO/USD| M5 |x, BCO/USD|M5, WTICO/USD|M5, XAU/USD|M15, SPX, |M5"}
	if got, want := Watched(vals, "M5"), []string{"BCO/USD", "SPX", "WTICO/USD"}; !slices.Equal(got, want) {
		t.Errorf("Watched M5 = %v, want %v", got, want)
	}
	if got := Watched(vals, "H1"); len(got) != 0 {
		t.Errorf("Watched H1 = %v, want none", got)
	}
	// A list with no instrument falls back to the settings pair, as Node parseWatchers does.
	for _, c := range []struct {
		name, gran string
		vals       map[string]any
		want       []string
	}{
		{"empty watchers", "M5", map[string]any{"watchers": "", "instrument": "WTICO/USD", "granularity": "M5"}, []string{"WTICO/USD"}},
		{"no-pair watchers", "H1", map[string]any{"watchers": " , |M5", "instrument": "SPX", "granularity": "H1"}, []string{"SPX"}},
		{"no settings", "M5", nil, []string{"BCO/USD"}},
		{"fallback of another granularity", "M5", map[string]any{"instrument": "SPX", "granularity": "H1"}, nil},
		{"fallback with surrounding spaces", "H1", map[string]any{"instrument": " SPX ", "granularity": " H1 "}, []string{"SPX"}},
	} {
		if got := Watched(c.vals, c.gran); !slices.Equal(got, c.want) {
			t.Errorf("%s: Watched %s = %v, want %v", c.name, c.gran, got, c.want)
		}
	}
}
