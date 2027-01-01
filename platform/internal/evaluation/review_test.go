package evaluation

import (
	"database/sql"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/research"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func addStrategy(t *testing.T, d *sql.DB, name string, version int, active bool, scope string) {
	t.Helper()
	exec(t, d, `INSERT INTO strategies(name,version,prompt,instruments,created_by,created_at,active,archived,dedicated)
		VALUES(?,?,'p',?,'test','2026-01-01T00:00:00.000000Z',?,0,0)`, name, version, scope, active)
}

func botFor(name string, enabled bool) map[string]any {
	return map[string]any{"enabled": enabled, "strategyName": name}
}

// review passes its result through JSON, because a later review reads its earlier ones from storage.
func review(t *testing.T, d *sql.DB, vals map[string]any, earlier ...Review) Review {
	t.Helper()
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	r, err := ReviewStrategies(t.Context(), tx, vals, earlier)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var stored Review
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestReviewTakesTheStrategiesThatTheBotTrades(t *testing.T) {
	d := seeded(t)
	hourly(t, d, "X", 0, 2, flat(100))
	day(t, d, 1, 0, 0.5) // a trade of strategy A
	day(t, d, 0, 1, 0.5) // a trade without a strategy, which the review leaves out
	addStrategy(t, d, "A", 1, true, "")
	addStrategy(t, d, "Scoped", 3, true, "X|H1, Y|M5")
	addStrategy(t, d, "Unused", 1, true, "")
	addStrategy(t, d, "Inactive", 1, false, "")
	for _, tc := range []struct {
		name string
		vals map[string]any
		want map[string][]string
	}{
		{"two pairs on one strategy", map[string]any{"watchers": "X|M5,Y|M5,X|H1", "bot": map[string]any{"bots": map[string]any{
			"X|M5": botFor("A", true), "X|H1": botFor("A", true), "Y|M5": botFor("Scoped", true)}}},
			map[string][]string{"A": {"X|H1", "X|M5"}, "Scoped": {"Y|M5"}}},
		{"disabled bot", map[string]any{"watchers": "X|M5", "bot": map[string]any{"bots": map[string]any{"X|M5": botFor("A", false)}}}, nil},
		{"unwatched pair", map[string]any{"watchers": "Y|M5", "bot": map[string]any{"bots": map[string]any{"X|M5": botFor("A", true)}}}, nil},
		{"pair outside the scope", map[string]any{"watchers": "X|M5,X|H1", "bot": map[string]any{"bots": map[string]any{
			"X|M5": botFor("Scoped", true), "X|H1": botFor("Scoped", true)}}}, map[string][]string{"Scoped": {"X|H1"}}},
		{"no active version", map[string]any{"watchers": "X|M5", "bot": map[string]any{"bots": map[string]any{"X|M5": botFor("Inactive", true)}}}, nil},
		{"default pair", map[string]any{"bot": map[string]any{"bots": map[string]any{"BCO/USD|M5": botFor("A", true)}}}, map[string][]string{"A": {"BCO/USD|M5"}}},
		{"old single-bot settings", map[string]any{"watchers": "X|M5,Y|M5", "bot": map[string]any{"enabled": true, "watchers": "Y|M5"}}, map[string][]string{"A": {"Y|M5"}}},
		{"a stock beside oanda", map[string]any{"watchers": "ALP/AAPL|M5,ALP/AAPL|M1,X|M5", "bot": map[string]any{"bots": map[string]any{
			"ALP/AAPL|M5": botFor("A", true), "ALP/AAPL|M1": botFor("A", true), "X|M5": botFor("A", true)}}}, map[string][]string{"A": {"X|M5", "ALP/AAPL|M5"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := review(t, d, tc.vals)
			if r.Entries == nil || len(r.Entries) != len(tc.want) || !slices.IsSortedFunc(r.Entries, func(a, b ReviewEntry) int { return strings.Compare(a.Name, b.Name) }) {
				t.Fatalf("entries: %+v, want %v", r.Entries, tc.want)
			}
			for _, e := range r.Entries {
				if !slices.Equal(e.Pairs, tc.want[e.Name]) || e.Verdict != TooEarly || e.Reason == "" || e.Decision != nil {
					t.Errorf("entry %+v, want pairs %v", e, tc.want[e.Name])
				}
				if e.Name == "A" && (e.Version != 1 || e.Trades != 1 || e.Days != 1 || !near(e.MeanR, 0.5)) ||
					e.Name == "Scoped" && (e.Version != 3 || e.Trades != 0 || e.Days != 0 || e.MeanR != nil) {
					t.Errorf("numbers: %+v", e)
				}
			}
		})
	}
}

func TestReviewReportsADatabaseError(t *testing.T) {
	vals := map[string]any{"watchers": "X|M5", "bot": map[string]any{"enabled": true}}
	named := map[string]any{"watchers": "X|M5", "bot": map[string]any{"bots": map[string]any{"X|M5": botFor("A", true)}}}
	for _, tc := range []struct {
		table string
		vals  map[string]any
	}{{"strategies", vals}, {"strategies", named}, {"ledger_journal", vals}, {"snapshots", vals}} {
		d := testutil.DB(t)
		exec(t, d, "ALTER TABLE "+tc.table+" RENAME TO gone")
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if r, err := ReviewStrategies(t.Context(), tx, tc.vals, nil); err == nil {
			t.Errorf("review without %s: %+v", tc.table, r)
		}
		tx.Rollback()
	}
}

func TestVerdictRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		days     int
		meanR    float64
		interval *[2]float64 // nil without a comparison
		verdict  string
		reason   string
	}{
		{"59 days", 59, 1, &[2]float64{0.1, 0.5}, TooEarly, ""},
		{"no comparison at the checkpoint", 60, 1, nil, TooEarly, ""},
		{"below 0", 60, -1, &[2]float64{-0.5, -0.1}, Retire, "worse than random entries"},
		{"below 0 with a profit", 60, 1, &[2]float64{-0.5, -0.1}, Retire, "worse than random entries"},
		{"upper bound 0", 60, -1, &[2]float64{-0.5, 0}, Watch, "no clear difference"},
		{"around 0", 60, 1, &[2]float64{-0.5, 0.5}, Watch, "no clear difference"},
		{"lower bound 0", 60, 1, &[2]float64{0, 0.5}, Watch, "no clear difference"},
		{"above 0 with a loss", 60, -1, &[2]float64{0.1, 0.5}, Watch, "no profit after costs"},
		{"above 0 with a mean R of 0", 60, 0, &[2]float64{0.1, 0.5}, Watch, "no profit after costs"},
		{"above 0 with a profit", 60, 1, &[2]float64{0.1, 0.5}, Keep, "on paper unchanged"},
	} {
		row := ScoreRow{Days: tc.days, MeanR: &tc.meanR}
		if tc.interval != nil {
			row.Baseline = &Baseline{excessR99: *tc.interval}
		}
		if verdict, reason := decide(row, nil).verdict(); verdict != tc.verdict || !strings.Contains(reason, tc.reason) {
			t.Errorf("%s: %s, %q", tc.name, verdict, reason)
		}
	}
}

// walk is strategy A on one pair with stored bars for all its days.
type walk struct {
	t       *testing.T
	d       *sql.DB
	vals    map[string]any
	days    int
	reviews []Review // newest first
}

func newWalk(t *testing.T) *walk {
	w := &walk{t: t, d: seeded(t), vals: map[string]any{"watchers": "X|H1", "bot": map[string]any{"bots": map[string]any{"X|H1": botFor("A", true)}}}}
	hourly(t, w.d, "X", 0, 301, flat(100))
	addStrategy(t, w.d, "A", 1, true, "")
	return w
}

// to books one trade of version 1 a day up to the given number of days. Its mean R is mid.
func (w *walk) to(days int, mid float64) {
	w.t.Helper()
	for ; w.days < days; w.days++ {
		day(w.t, w.d, 1, w.days, alternate(w.days, mid))
	}
}

// comparison removes or restores the spread of the first trade, which the comparison needs.
func (w *walk) comparison(on bool) {
	w.t.Helper()
	context := "{}"
	if on {
		context = `{"spread":1}`
	}
	exec(w.t, w.d, "UPDATE ledger_journal SET context=? WHERE action='open' AND position_id=1", context)
}

// next makes the next review and checks its only entry. A checkpoint of 0 means no decision.
func (w *walk) next(verdict string, checkpoint, decidedDays int) ReviewEntry {
	w.t.Helper()
	r := review(w.t, w.d, w.vals, w.reviews...)
	w.reviews = slices.Insert(w.reviews, 0, r)
	if len(r.Entries) != 1 {
		w.t.Fatalf("entries: %+v", r.Entries)
	}
	e := r.Entries[0]
	if e.Verdict != verdict || (e.Decision == nil) != (checkpoint == 0) ||
		e.Decision != nil && (e.Decision.Checkpoint != checkpoint || e.Decision.Days != decidedDays) {
		w.t.Fatalf("after %d days: %+v, decision %+v, want %s from %d days", w.days, e, e.Decision, verdict, decidedDays)
	}
	return e
}

// fresh is the verdict that the current numbers would give without an earlier review.
func (w *walk) fresh() string {
	w.t.Helper()
	return review(w.t, w.d, w.vals).Entries[0].Verdict
}

func TestVerdictStaysBetweenCheckpoints(t *testing.T) {
	w := newWalk(t)
	w.to(59, 0.4)
	if e := w.next(TooEarly, 0, 0); !strings.Contains(e.Reason, "59 of the 60") || e.ExcessR == nil {
		t.Errorf("59 days: %+v", e)
	}
	w.to(60, 0.4)
	first := w.next(Keep, 60, 60)
	if dec := first.Decision; !near(&dec.MeanR, 0.4) || !near(&dec.ExcessR, 0.5) || !near(first.ExcessR, 0.5) || !(dec.ExcessRInterval[0] > 0 && dec.ExcessRInterval[1] > 0.5) {
		t.Errorf("decision: %+v", dec)
	}
	same := func(e, before ReviewEntry, otherwise string) {
		t.Helper()
		if !reflect.DeepEqual(e.Decision, before.Decision) || e.Reason != before.Reason || *e.ExcessR == *before.ExcessR || w.fresh() != otherwise {
			t.Errorf("after %d days: %+v, decision %+v, want decision %+v and fresh verdict %s, got %s", w.days, e, e.Decision, before.Decision, otherwise, w.fresh())
		}
	}
	w.to(61, 0.4)
	exec(t, w.d, "UPDATE ledger_trades SET realized=-1e6 WHERE id=61") // one loss that widens the interval to both sides of 0
	same(w.next(Keep, 60, 60), first, Watch)
	w.to(119, 0.4)
	same(w.next(Keep, 60, 60), first, Watch)
	w.to(120, 0.4)
	second := w.next(Watch, 120, 120)
	w.to(239, 0.4)
	exec(t, w.d, "UPDATE ledger_trades SET realized=-1e6 WHERE id>120")
	same(w.next(Watch, 120, 120), second, Retire)
	w.to(240, 0.4)
	third := w.next(Retire, 240, 240)
	if !strings.Contains(third.Reason, "last decision") || strings.Contains(second.Reason, "last decision") {
		t.Errorf("reasons: %q, %q", second.Reason, third.Reason)
	}
	w.to(300, 0.4)
	exec(t, w.d, "UPDATE ledger_trades SET realized=10")
	same(w.next(Retire, 240, 240), third, Keep)
}

func TestReviewAfterAGapDecidesTheNewestCheckpoint(t *testing.T) {
	w := newWalk(t)
	w.to(50, 0.4)
	w.next(TooEarly, 0, 0)
	w.to(130, 0.4)
	w.next(Keep, 120, 130)
	w.to(131, 0.4)
	w.next(Keep, 120, 130)
}

func TestReviewWithoutAComparisonDecidesNothing(t *testing.T) {
	w := newWalk(t)
	w.to(60, 0.4)
	w.comparison(false)
	if e := w.next(TooEarly, 0, 0); !strings.Contains(e.Reason, "comparison with random entries is missing") || e.ExcessR != nil {
		t.Errorf("no comparison at 60: %+v", e)
	}
	w.to(260, 0.4)
	w.next(TooEarly, 0, 0)
	w.comparison(true)
	if e := w.next(Keep, 240, 260); !strings.Contains(e.Reason, "last decision") {
		t.Errorf("first comparison at 260: %+v", e)
	}

	w = newWalk(t)
	w.to(60, 0.4)
	kept := w.next(Keep, 60, 60)
	w.to(121, 0.4)
	w.comparison(false)
	if e := w.next(Keep, 60, 60); !reflect.DeepEqual(e.Decision, kept.Decision) || e.ExcessR != nil {
		t.Errorf("no comparison at 120: %+v", e)
	}
	w.comparison(true)
	w.next(Keep, 120, 121)
}

func TestNewVersionStartsWithoutEvidence(t *testing.T) {
	w := newWalk(t)
	w.to(60, 0.4)
	kept := w.next(Keep, 60, 60)
	addStrategy(t, w.d, "A", 2, false, "")
	activate := func(version int) {
		exec(t, w.d, "UPDATE strategies SET active=0")
		exec(t, w.d, "UPDATE strategies SET active=1 WHERE version=?", version)
	}
	activate(2)
	if e := w.next(TooEarly, 0, 0); e.Version != 2 || e.Trades != 0 {
		t.Errorf("new version: %+v", e)
	}
	activate(1)
	w.to(61, 0.4)
	if e := w.next(Keep, 60, 60); e.Version != 1 || e.Trades != 61 || !reflect.DeepEqual(e.Decision, kept.Decision) {
		t.Errorf("version 1 again: %+v", e)
	}
}

func TestBalanceResetRemovesTheDecision(t *testing.T) {
	w := newWalk(t)
	w.to(60, 0.4)
	w.next(Keep, 60, 60)
	before := w.reviews
	reset := func(key string) {
		t.Helper()
		if err := ledger.ResetBalance(t.Context(), w.d, key, hour(w.days-1, 20)); err != nil {
			t.Fatal(err)
		}
	}
	reset("first")
	if e := w.next(TooEarly, 0, 0); e.Days != 0 || w.reviews[0].Reset == nil || !w.reviews[0].Reset.Equal(hour(59, 20)) || before[0].Reset != nil {
		t.Errorf("after the reset: %+v, trades count from %v", e, w.reviews[0].Reset)
	}
	// Without a review between the reset and 60 new entry days, the newest earlier entry is from before the reset.
	w.reviews = before
	w.to(120, -0.8)
	exec(t, w.d, "UPDATE ledger_journal SET context='{}' WHERE action='open' AND position_id=61")
	w.next(TooEarly, 0, 0)
	exec(t, w.d, `UPDATE ledger_journal SET context='{"spread":1}' WHERE action='open' AND position_id=61`)
	w.reviews = before
	w.next(Retire, 60, 60)
	w.to(121, -0.8)
	w.next(Retire, 60, 60) // the same reset
	reset("second")
	w.next(TooEarly, 0, 0)
}

func TestIntervalsComeFromTheSameResamples(t *testing.T) {
	// Each resample is one day, so the means are 0 to 1000 and each percentile is a tenth of its mean.
	vals, day, reps := make([]float64, 1001), make([]int, 1001), make([][]int, 1001)
	for i := range vals {
		vals[i], day[i], reps[i] = float64(i), i, []int{i}
	}
	mean, ci95, ci99 := meanInterval(vals, day, len(vals), reps)
	if mean != 500 {
		t.Errorf("mean %v", mean)
	}
	checkRange(t, "95%", &ci95, 25, 975)
	checkRange(t, "99%", &ci99, 5, 995)
}

// A false alarm is an interval on one side of 0 at any checkpoint of a version without an edge. The mean R is set above
// 0, so that keep stands for each interval above 0.
func TestFalseAlarmRate(t *testing.T) {
	const histories = 500
	resamples := map[int][][]int{}
	for _, n := range checkpoints {
		resamples[n] = research.DayBlocks(rand.New(rand.NewPCG(baselineSeed, baselineSeed)), n, blockDays, bootstrapReps)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	alarms := 0
	for range histories {
		excess, day := make([]float64, 240), make([]int, 240)
		for i := range excess {
			excess[i], day[i] = rng.NormFloat64(), i
		}
		var dec *Decision
		alarm := false
		for _, n := range checkpoints {
			b := &Baseline{}
			b.ExcessR, b.ExcessRInterval, b.excessR99 = meanInterval(excess[:n], day[:n], n, resamples[n])
			dec = decide(ScoreRow{Days: n, MeanR: new(1.0), Baseline: b}, dec)
			verdict, _ := dec.verdict()
			alarm = alarm || verdict == Keep || verdict == Retire
		}
		if alarm {
			alarms++
		}
	}
	t.Logf("%d of %d histories have a false alarm", alarms, histories)
	if alarms == 0 || alarms > histories*8/100 {
		t.Errorf("%d of %d histories have a false alarm, want at most 8%%", alarms, histories)
	}
}
