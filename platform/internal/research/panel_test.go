package research

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/backtest"
)

const frozenPanel = "../../../docs/research/experiments/panel/spec.json"

func panelSpec(t *testing.T) PanelSpec {
	t.Helper()
	s, err := ParsePanelSpec(mustRead(t, frozenPanel))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// panelInputs applies the edits to the frozen spec and sets the sha256 of both CSV texts,
// whether the frozen spec holds null or a hash.
func panelInputs(t *testing.T, predictions, candles string, edits ...[2]string) PanelInputs {
	t.Helper()
	spec := string(mustRead(t, frozenPanel))
	files := map[string][]byte{}
	for path, text := range map[string]string{"tmp/research-export/predictions.csv": predictions, "tmp/research-export/candles-ba-m1-predictions.csv": candles} {
		files[path] = []byte(text)
		m := regexp.MustCompile(regexp.QuoteMeta(path) + `",\s*"sha256": (null|"[0-9a-f]{64}")`).FindStringSubmatchIndex(spec)
		if m == nil {
			t.Fatalf("the spec holds no sha256 value for %s", path)
		}
		spec = spec[:m[2]] + `"` + sha([]byte(text)) + `"` + spec[m[3]:]
	}
	for _, e := range edits {
		next := strings.Replace(spec, e[0], e[1], 1)
		if next == spec {
			t.Fatalf("edit %q did not change the spec", e[0])
		}
		spec = next
	}
	return PanelInputs{SpecJSON: []byte(spec), Platform: "test", Read: func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, fs.ErrNotExist
	}}
}

func panelResult(t *testing.T, in PanelInputs) (PanelArtifact, string) {
	t.Helper()
	report, artifact, err := RunPanel(in)
	if err != nil {
		t.Fatal(err)
	}
	var art PanelArtifact
	if err := json.Unmarshal(artifact, &art); err != nil {
		t.Fatal(err)
	}
	return art, string(report)
}

var (
	predictionsHead = strings.Join(panelHeader, ",") + "\n"
	candlesHead     = strings.Join(header, ",") + "\n"
)

// prediction is one export row; probs is long, short, no trade.
func prediction(inst, gran, forming, price string, horizon int, asked, action string, probs ...float64) string {
	return fmt.Sprintf("%s,%s,2026-12-01T00:00:00Z,%s,%s,%d,%s,%s,\"{\"\"long\"\":%g,\"\"short\"\":%g,\"\"no_trade\"\":%g}\"\n",
		inst, gran, forming, price, horizon, asked, action, probs[0], probs[1], probs[2])
}

// bar is one M1 row whose ask is the bid plus spread.
func bar(inst, at string, o, h, l, c, spread float64) string {
	return fmt.Sprintf("%s,M1,%s,%.2f,%.2f,%.2f,%.2f,%.2f,%.2f,%.2f,%.2f,1\n", inst, at, o, h, l, c, o+spread, h+spread, l+spread, c+spread)
}

// sixRuns are six M1 runs with a horizon of 3 bars, one per day, on bars with a spread of
// 0.02 and a first bid open of 10.
//
//	run  no trade  long  short  action    move  excursion  (in spreads)
//	1    0.1       0.6   0.3    long      +4    4
//	2    0.2       0.3   0.5    short     -2    2
//	3    0.3       0.4   0.3    long      -1    1
//	4    0.4       0.3   0.3    no_trade   0    5
//	5    0.5       0.3   0.2    long      +1    1
//	6    0.6       0.2   0.2    no_trade  -1    1
func sixRuns() (predictions, candles string) {
	predictions, candles = predictionsHead, candlesHead
	for k, r := range []struct {
		noTrade, long, short float64
		action               string
		move, high           float64
	}{
		{0.1, 0.6, 0.3, "long", 0.08, 0}, {0.2, 0.3, 0.5, "short", -0.04, 0}, {0.3, 0.4, 0.3, "long", -0.02, 0},
		{0.4, 0.3, 0.3, "no_trade", 0, 0.10}, {0.5, 0.3, 0.2, "long", 0.02, 0}, {0.6, 0.2, 0.2, "no_trade", -0.02, 0},
	} {
		day := fmt.Sprintf("2026-12-%02dT10:0", k+1)
		predictions += prediction("WTICO/USD", "M1", fmt.Sprint((k+1)%2), "10.01", 3, day+"0:00.000Z", r.action, r.long, r.short, r.noTrade)
		candles += bar("WTICO/USD", day+"0:00Z", 10, 10, 10, 10, 0.02)
		candles += bar("WTICO/USD", day+"1:00Z", 10, 10+r.high, 10, 10, 0.02)
		candles += bar("WTICO/USD", day+"2:00Z", 10, 10+max(r.move, 0), 10+min(r.move, 0), 10+r.move, 0.02)
	}
	return predictions, candles
}

var smallLimits = [][2]string{
	{"\"minRuns\": {\n      \"value\": 30", "\"minRuns\": {\n      \"value\": 1"},
	{"\"minDays\": {\n      \"value\": 20", "\"minDays\": {\n      \"value\": 1"},
}

func wantInterval(t *testing.T, name string, got Interval, est, lo, hi float64) {
	t.Helper()
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if !got.OK || !near(got.Est, est) || !near(got.Lo, lo) || !near(got.Hi, hi) {
		t.Errorf("%s = %+v, want %v [%v, %v]", name, got, est, lo, hi)
	}
}

// With six days a replicate is the block of days 1 to 5 or 2 to 6 plus day 1 or day 2.
// Each of the four has a chance of a quarter, so the 2.5th and 97.5th percentiles are the
// smallest and the largest of the four values.
func TestPanelMeasuresMatchTheValuesWorkedOutByHand(t *testing.T) {
	predictions, candles := sixRuns()
	art, report := panelResult(t, panelInputs(t, predictions, candles, smallLimits...))
	if art.Stored != 6 || art.Scored != 6 || art.Days != 6 || len(art.Tables) != 3 {
		t.Fatalf("stored %d, scored %d, days %d, tables %d", art.Stored, art.Scored, art.Days, len(art.Tables))
	}
	a := art.Tables[0]
	// positions 5/3 and 10/3 of the sorted probabilities
	if math.Abs(a.LowerEdge-0.8/3) > 1e-8 || math.Abs(a.UpperEdge-1.3/3) > 1e-8 {
		t.Errorf("edges %v and %v, want 0.2667 and 0.4333", a.LowerEdge, a.UpperEdge)
	}
	var names []string
	for _, c := range a.Terciles {
		names = append(names, fmt.Sprintf("%s %d %d", c.Name, c.Runs, c.Days))
	}
	if got := strings.Join(names, ", "); got != "bottom 2 2, middle 2 2, top 2 2" {
		t.Fatalf("terciles %s", got)
	}
	wantInterval(t, "bottom move", a.Terciles[0].AbsMove, 3, 2, 10./3)
	wantInterval(t, "bottom excursion", a.Terciles[0].Excursion, 0.5, 0, 2./3)
	wantInterval(t, "middle excursion", a.Terciles[1].Excursion, 0.5, 0.5, 0.5)
	wantInterval(t, "top move", a.Terciles[2].AbsMove, 1, 1, 1)
	wantInterval(t, "top excursion", a.Terciles[2].Excursion, 0, 0, 0)
	wantInterval(t, "bottom minus top", a.BottomMinusTop, 2, 1, 7./3)
	if a.Directional != 4 || a.DirectionalDays != 4 {
		t.Errorf("directional %d on %d days, want 4 on 4", a.Directional, a.DirectionalDays)
	}
	wantInterval(t, "hit rate", a.HitRate, 0.75, 0.75, 0.8)
	wantInterval(t, "hit rate minus 50%", a.HitMinusHalf, 0.25, 0.25, 0.3)
	wantInterval(t, "base rate", a.BaseRate, 0.375, 0.375, 7./15)
	wantInterval(t, "hit rate minus base rate", a.HitMinusBase, 0.375, 1./3, 0.4)
	wantInterval(t, "brier", a.Brier, 2.63/6, 2.2/6, 2.72/6)
	wantInterval(t, "climatology", a.Climatology, 17./36, 13./36, 17./36)
	if a.Decision1 != "useful filter" || a.Decision2 != "beats chance" {
		t.Errorf("decisions %q and %q", a.Decision1, a.Decision2)
	}
	forming, closed := art.Tables[1], art.Tables[2]
	if forming.Runs != 3 || closed.Runs != 3 || forming.Decision1+forming.Decision2+closed.Decision1+closed.Decision2 != "" {
		t.Errorf("forming %+v, closed %+v: want 3 runs each and no decision", forming, closed)
	}
	// runs 1, 3 and 5 are long with two hits; the four replicates give 3/4, 2/3, 2/3 and 1/2
	wantInterval(t, "forming hit rate", forming.HitRate, 2./3, 0.5, 0.75)
	// run 2 minus run 6; the two replicates without day 6 have no top run and are dropped
	wantInterval(t, "closed bottom minus top", closed.BottomMinusTop, 1, 1, 1)
	// each table has its own edges: 0.1, 0.3, 0.5 and 0.2, 0.4, 0.6
	if math.Abs(forming.LowerEdge-0.7/3) > 1e-8 || math.Abs(closed.LowerEdge-1/3.) > 1e-8 {
		t.Errorf("lower edges %v and %v, want 0.2333 and 0.3333", forming.LowerEdge, closed.LowerEdge)
	}
	for _, want := range []string{
		"- Question 1, not-trade filter: useful filter.\n- Question 2, entry check: beats chance.\n",
		"| WTICO/USD | M1 | closed | 3 | 3 |\n| WTICO/USD | M1 | forming | 3 | 3 |\n",
		"| bottom | 2 | 2 | +3.000 [+2.000, +3.333] | +0.500 [+0.000, +0.667] |\n",
		"| Base rate | +0.375 [+0.375, +0.467] |\n",
		"| Climatology Brier score | +0.472 [+0.361, +0.472] |\n",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report does not hold %q", want)
		}
	}
	for _, v := range panelSpec(t).declared() {
		if v.name != "minRuns" && v.name != "minDays" && !strings.Contains(report, fmt.Sprintf("| %s | %s | %s | %s |\n", v.name, v.value, v.label, v.source)) {
			t.Errorf("report does not label %s", v.name)
		}
	}
}

func TestPanelRunIsDeterministicAndTheFrozenLimitsRefuseADecisionOnSixRuns(t *testing.T) {
	predictions, candles := sixRuns()
	in := panelInputs(t, predictions, candles)
	r1, a1, err1 := RunPanel(in)
	r2, a2, err2 := RunPanel(in)
	if err1 != nil || err2 != nil || !bytes.Equal(r1, r2) || !bytes.Equal(a1, a2) {
		t.Fatalf("two runs differ or fail: %v, %v", err1, err2)
	}
	if !strings.Contains(string(r1), "- Question 1, not-trade filter: insufficient evidence.\n- Question 2, entry check: insufficient evidence.\n") {
		t.Error("six runs must give two decisions of insufficient evidence")
	}
}

func TestPanelCountsEveryExclusionReasonOnceAndTheScoredGroups(t *testing.T) {
	const day = "2026-12-01T"
	row := func(inst, gran, price string, horizon int, asked string, noTrade float64) string {
		return prediction(inst, gran, "1", price, horizon, day+asked, "long", 0.5, 0.2, noTrade)
	}
	valid := row("WTICO/USD", "M1", "10", 3, "10:00:00Z", 0.3)
	missing := strings.Replace(valid, `""no_trade"":0.3`, `""other"":0.3`, 1)
	predictions := predictionsHead +
		strings.Replace(valid, `""long"":0.5`, `""long"":1.5`, 1) + // invalid_probabilities
		strings.Replace(valid, `""short"":0.2`, `""other"":0.2`, 1) + // invalid_probabilities
		row("WTICO/USD", "M1", "10", 3, "10:20:00Z", 0.3) + // censored: asked after the last bar
		row("WTICO/USD", "M2", "", 3, "10:00:00Z", 1.5) + // no_price is checked first
		row("WTICO/USD", "M2", "10", 3, "10:00:00Z", 1.5) + // invalid_probabilities before the granularity
		row("WTICO/USD", "M1", "10", 3, "10:00:00Z", -0.1) + missing + // invalid_probabilities
		row("NONE/USD", "M2", "10", 3, "10:00:00Z", 0.3) + // unsupported_granularity before no_candles
		row("NONE/USD", "M1", "10", 3, "10:00:00Z", 0.3) + // no_candles
		row("WTICO/USD", "M1", "10", 3, "10:10:00.001Z", 0.3) + // censored: the last bar ends at 10:13
		row("WTICO/USD", "M1", "10", 3, "10:10:00Z", 0.3) + // scored: the window ends with the last bar
		row("WTICO/USD", "M1", "10", 1, "10:00:30Z", 0.3) + // window_gap: no bar fits into the window
		row("WTICO/USD", "M5", "10", 2, "10:02:00Z", 0.3) + // window_gap: 7 minutes without a bar
		row("WTICO/USD", "M5", "10", 1, "10:05:00Z", 0.3) + // no_spread: the first bar has a spread of 0
		row("WTICO/USD", "M15", "10", 1, "09:50:00Z", 0.3) // scored: 10 minutes are less than one candle
	candles := candlesHead +
		bar("WTICO/USD", day+"10:00:00Z", 10, 10, 10, 10, 0.02) +
		bar("WTICO/USD", day+"10:01:00Z", 10, 10, 10, 10, 0.02) +
		bar("WTICO/USD", day+"10:09:00Z", 10, 10, 10, 10, 0) +
		bar("WTICO/USD", day+"10:10:00Z", 10, 10, 10, 10, 0.02) +
		bar("WTICO/USD", day+"10:11:00Z", 10, 10, 10, 10, 0.02) +
		bar("WTICO/USD", day+"10:12:00Z", 10, 10, 10, 10, 0.02)
	art, report := panelResult(t, panelInputs(t, predictions, candles))
	want := map[string]int{"no_price": 1, "invalid_probabilities": 5, "unsupported_granularity": 1, "no_candles": 1, "censored": 2, "window_gap": 2, "no_spread": 1}
	for _, r := range panelReasons {
		if art.Excluded[r] != want[r] {
			t.Errorf("%s = %d, want %d", r, art.Excluded[r], want[r])
		}
		if !strings.Contains(report, fmt.Sprintf("| %s | %d |\n", r, want[r])) {
			t.Errorf("report does not count %s", r)
		}
	}
	if art.Stored != 15 || art.Scored != 2 {
		t.Errorf("stored %d and scored %d, want 15 and 2", art.Stored, art.Scored)
	}
	for _, g := range art.Groups {
		scored := map[string]int{"M1": 1, "M15": 1}[g.Granularity]
		if g.Instrument == "NONE/USD" {
			scored = 0
		}
		if !g.Forming || g.Scored != scored {
			t.Errorf("group %+v, want %d scored forming runs", g, scored)
		}
	}
}

// panelRunAt is a valid run asked at 10:00 on 2026-12-01.
func panelRunAt(gran string, horizon int64) panelRun {
	half := 0.5
	r := panelRun{Granularity: gran, Priced: true, Horizon: horizon, Asked: utcAt("2026-12-01T10:00:00Z"), Action: "long"}
	r.Probs.Long, r.Probs.Short, r.Probs.NoTrade = &half, &half, &half
	return r
}

// The gap rule at its three places: before the first bar, between bars and after the last.
func TestPanelWindowGapLimit(t *testing.T) {
	s := panelSpec(t)
	// 3 M5 candles and 15 M1 candles: both windows are 15 minutes and both limits are 5
	// minutes, for M1 because the minimum gap is longer than its candle
	runs := []panelRun{panelRunAt("M5", 3), panelRunAt("M1", 15)}
	for _, c := range []struct {
		name string
		bars []string
		want string
	}{
		{"before, 5 minutes", []string{"10:05:00", "10:09:00", "10:14:00", "10:30:00"}, ""},
		{"before, over 5 minutes", []string{"10:05:01", "10:09:00", "10:14:00", "10:30:00"}, "window_gap"},
		{"between, 5 minutes", []string{"10:00:00", "10:06:00", "10:12:00", "10:30:00"}, ""},
		{"between, over 5 minutes", []string{"10:00:00", "10:06:01", "10:12:00", "10:30:00"}, "window_gap"},
		{"after, 5 minutes", []string{"10:00:00", "10:04:00", "10:09:00", "10:30:00"}, ""},
		{"after, over 5 minutes", []string{"10:00:00", "10:04:00", "10:08:59", "10:30:00"}, "window_gap"},
	} {
		var b panelBars
		for _, clock := range c.bars {
			at := utcAt("2026-12-01T" + clock + "Z")
			b.bid = append(b.bid, backtest.Candle{Time: at, Open: 10, High: 10, Low: 10, Close: 10})
			b.ask = append(b.ask, backtest.Candle{Time: at, Open: 10.02, High: 10.02, Low: 10.02, Close: 10.02})
		}
		for _, r := range runs {
			if _, got := scorePanelRun(s, r, b); got != c.want {
				t.Errorf("%s %s: %q, want %q", r.Granularity, c.name, got, c.want)
			}
		}
	}
}

func TestPanelRoundingKeepsFloatErrorOutOfTheMoveAndTheExcursion(t *testing.T) {
	r := panelRunAt("M1", 1)
	// the same mid from other prices, and a high exactly 4 spreads above the mid open
	x, reason := scorePanelRun(panelSpec(t), r, panelBars{
		bid: []backtest.Candle{{Time: r.Asked, Open: 80.10, High: 80.22, Low: 80.10, Close: 80.11}},
		ask: []backtest.Candle{{Time: r.Asked, Open: 80.13, High: 80.25, Low: 80.13, Close: 80.12}},
	})
	if reason != "" || x.Move != 0 || !x.Excursion {
		t.Errorf("reason %q, move %g, excursion %v; want a zero move and an excursion of 4 spreads", reason, x.Move, x.Excursion)
	}
}

func TestPanelExcursionCountsALowBelowTheOpen(t *testing.T) {
	r := panelRunAt("M1", 1)
	// the spread is 0.03 and the mid open is 80.115, so 4 spreads below is a mid low of 79.995
	for low, want := range map[float64]bool{79.98: true, 79.99: false} {
		x, reason := scorePanelRun(panelSpec(t), r, panelBars{
			bid: []backtest.Candle{{Time: r.Asked, Open: 80.10, High: 80.10, Low: low, Close: 80.10}},
			ask: []backtest.Candle{{Time: r.Asked, Open: 80.13, High: 80.13, Low: low + 0.03, Close: 80.13}},
		})
		if reason != "" || x.Excursion != want {
			t.Errorf("bid low %g: reason %q, excursion %v, want %v", low, reason, x.Excursion, want)
		}
	}
}

// decisionRuns are bottom runs with a move of 2 spreads, 28 middle runs and top runs with
// a move of 1 spread, each group spread over its number of days.
func decisionRuns(bottom, bottomDays, top, topDays int) []panelScored {
	var out []panelScored
	zero := 0.0
	for _, g := range []struct {
		n, days       int
		noTrade, move float64
	}{{bottom, bottomDays, 0.1, 2}, {28, 20, 0.5, 1}, {top, topDays, 0.9, 1}} {
		for k := range g.n {
			x := panelScored{NoTrade: g.noTrade, AbsMove: g.move}
			x.Asked, x.Action = time.Date(2026, 11, 1+k%g.days, 10, 0, 0, 0, time.UTC), "no_trade"
			x.Probs.Long, x.Probs.Short = &zero, &zero
			out = append(out, x)
		}
	}
	return out
}

func TestPanelQuestion1NeedsEnoughRunsAndDaysInBothTerciles(t *testing.T) {
	for _, c := range []struct {
		bottom, bottomDays, top, topDays int
		want                             string
	}{
		{30, 20, 30, 20, "useful filter"},
		{29, 20, 30, 20, "insufficient evidence"},
		{30, 19, 30, 20, "insufficient evidence"},
		{30, 20, 29, 20, "insufficient evidence"},
		{30, 20, 30, 19, "insufficient evidence"},
	} {
		tables, _ := analyzePanel(panelSpec(t), decisionRuns(c.bottom, c.bottomDays, c.top, c.topDays))
		a := tables[0]
		if len(a.Terciles) != 3 || a.Terciles[0].Runs != c.bottom || a.Terciles[0].Days != c.bottomDays || a.Terciles[2].Runs != c.top || a.Terciles[2].Days != c.topDays {
			t.Fatalf("%+v: terciles %+v", c, a.Terciles)
		}
		if a.BottomMinusTop.Lo != 1 || a.Decision1 != c.want {
			t.Errorf("%+v: interval %+v, decision %q", c, a.BottomMinusTop, a.Decision1)
		}
	}
}

func TestPanelQuestion1ReadsInvertedAndRefusesEqualEdges(t *testing.T) {
	runs := decisionRuns(30, 20, 30, 20)
	for k := range runs {
		runs[k].NoTrade = 1 - runs[k].NoTrade
	}
	tables, _ := analyzePanel(panelSpec(t), runs)
	if got := tables[0].Decision1; got != "inverted" {
		t.Errorf("reversed terciles: %q, want inverted", got)
	}
	for k := range runs {
		runs[k].NoTrade = 0.5
	}
	tables, _ = analyzePanel(panelSpec(t), runs)
	if a := tables[0]; a.Terciles != nil || a.BottomMinusTop.OK || a.Decision1 != "insufficient evidence" {
		t.Errorf("equal edges: %+v, want no terciles and insufficient evidence", a)
	}
}

func TestPanelQuestion2NeedsEnoughRunsAndDaysAndReadsBothSides(t *testing.T) {
	for _, c := range []struct {
		runs, days int
		action     string
		want       string
	}{
		{30, 20, "long", "beats chance"},
		{30, 20, "short", "worse than chance"},
		{29, 20, "long", "insufficient evidence"},
		{30, 19, "long", "insufficient evidence"},
	} {
		sc := decisionRuns(30, 20, 30, 20)
		for k := range sc {
			sc[k].Move = -1
			if k < c.runs {
				sc[k].Move, sc[k].Action = 1, c.action
				sc[k].Asked = time.Date(2026, 11, 1+k%c.days, 10, 0, 0, 0, time.UTC)
			}
		}
		tables, _ := analyzePanel(panelSpec(t), sc)
		a := tables[0]
		if a.Directional != c.runs || a.DirectionalDays != c.days || a.HitMinusBase.Lo <= 0 && a.HitMinusBase.Hi >= 0 {
			t.Fatalf("%+v: %d runs on %d days, interval %+v", c, a.Directional, a.DirectionalDays, a.HitMinusBase)
		}
		if a.Decision2 != c.want {
			t.Errorf("%+v: decision %q", c, a.Decision2)
		}
	}
	// when every run is long, the hit rate is the base rate and nothing is decided
	sc := decisionRuns(30, 20, 30, 20)
	for k := range sc {
		sc[k].Action, sc[k].Move = "long", float64(k%3-1)
	}
	tables, _ := analyzePanel(panelSpec(t), sc)
	if a := tables[0]; a.HitMinusBase.Lo != 0 || a.HitMinusBase.Hi != 0 || a.Decision2 != "insufficient evidence" {
		t.Errorf("only long runs: %+v, %q", a.HitMinusBase, a.Decision2)
	}
}

func TestPanelRunsWithoutAnyScoredRun(t *testing.T) {
	art, report := panelResult(t, panelInputs(t, predictionsHead, candlesHead))
	if art.Scored != 0 || art.Tables[0].Decision1 != "insufficient evidence" || art.Tables[0].Decision2 != "insufficient evidence" {
		t.Errorf("artifact %+v", art)
	}
	if !strings.Contains(report, "| Hit rate | n/a |\n") || !strings.Contains(report, "no run is scored") {
		t.Error("an empty table must print n/a")
	}
}

func TestPanelRefusesANullOrDifferentExportSHA256(t *testing.T) {
	predictions, candles := sixRuns()
	good := panelInputs(t, predictions, candles)
	for _, c := range []struct{ name, path, text string }{
		{"predictions", "tmp/research-export/predictions.csv", predictions},
		{"candles", "tmp/research-export/candles-ba-m1-predictions.csv", candles},
	} {
		in := good
		in.SpecJSON = bytes.Replace(good.SpecJSON, []byte(`"`+sha([]byte(c.text))+`"`), []byte("null"), 1)
		if _, _, err := RunPanel(in); err == nil || !strings.Contains(err.Error(), c.path+": the spec holds no sha256") {
			t.Errorf("null %s sha256: %v", c.name, err)
		}
		in = good
		in.Read = func(p string) ([]byte, error) {
			b, err := good.Read(p)
			if p == c.path {
				b = append(bytes.Clone(b), '\n')
			}
			return b, err
		}
		if _, _, err := RunPanel(in); err == nil || !strings.Contains(err.Error(), c.path+": sha256 ") || !strings.Contains(err.Error(), "a new export is a new study") {
			t.Errorf("different %s sha256: %v", c.name, err)
		}
	}
	in := good
	in.Read = func(string) ([]byte, error) { return nil, fs.ErrNotExist }
	if _, _, err := RunPanel(in); err == nil {
		t.Error("a missing export must stop the run")
	}
}

func TestPanelStopsAtAMalformedPredictionRowAndNamesTheLine(t *testing.T) {
	good := prediction("WTICO/USD", "M1", "1", "10", 3, "2026-12-01T10:00:00Z", "long", 0.5, 0.2, 0.3)
	for name, edit := range map[string][2]string{
		"instrument":    {"WTICO/USD", "WTICO|USD"},
		"granularity":   {"M1", "<b>"},
		"candle_time":   {"2026-12-01T00:00:00Z", "2026-12-01"},
		"forming":       {",1,10,", ",2,10,"},
		"price":         {",10,3,", ",NaN,3,"},
		"horizon_bars":  {",3,2026", ",0,2026"},
		"asked_at":      {"2026-12-01T10:00:00Z", "10:00"},
		"action":        {",long,", ",buy,"},
		"probabilities": {`"{""long""`, `"[""long""`},
		"wrong number":  {",long,", ","},
	} {
		bad := strings.Replace(good, edit[0], edit[1], 1)
		if bad == good {
			t.Fatalf("%s: the edit did not change the row", name)
		}
		_, err := loadPanelRuns([]byte(predictionsHead + good + bad))
		if err == nil || !strings.Contains(err.Error(), "line 3") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: want a refusal that names the field and line 3, got %v", name, err)
		}
	}
	for _, horizon := range []string{"32768", "-1", "1.5"} {
		if _, err := loadPanelRuns([]byte(predictionsHead + strings.Replace(good, ",3,2026", ","+horizon+",2026", 1))); err == nil || !strings.Contains(err.Error(), "line 2: malformed horizon_bars") {
			t.Errorf("horizon %s: %v", horizon, err)
		}
	}
	if _, err := loadPanelRuns([]byte("instrument\n")); err == nil || !strings.Contains(err.Error(), "header") {
		t.Errorf("wrong header: %v", err)
	}
}

func TestPanelStopsAtAMalformedCandleRowAndNamesTheInstrumentOrTheExportLine(t *testing.T) {
	a := bar("EUR/USD", "2026-12-01T10:00:00Z", 1, 1, 1, 1, 0.02) + bar("EUR/USD", "2026-12-01T10:01:00Z", 1, 1, 1, 1, 0.02)
	b := bar("WTICO/USD", "2026-12-01T10:00:00Z", 10, 10, 10, 10, 0.02)
	next := bar("WTICO/USD", "2026-12-01T10:01:00Z", 10, 10, 10, 10, 0.02)
	// the bad row is line 5 of the export and line 3 of the header and the WTICO/USD rows
	const part = "candles, header and WTICO/USD rows only: data line 3: "
	for name, c := range map[string]struct{ last, where string }{
		"not after the previous row": {b, part},
		"invalid syntax":             {strings.Replace(next, "10.02", "x", 1), part},
		"M5 is not":                  {strings.Replace(next, "M1", "M5", 1), part},
		"wrong number of fields":     {"WTICO/USD,M1\n", "line 5"},
	} {
		_, err := loadPanelBars([]byte(candlesHead + a + b + c.last))
		if err == nil || !strings.Contains(err.Error(), c.where) || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "a new export is a new study") {
			t.Errorf("want a refusal for %q that names %q, got %v", name, c.where, err)
		}
	}
	bars, err := loadPanelBars([]byte(candlesHead + a + b))
	if err != nil || len(bars["EUR/USD"].bid) != 2 || len(bars["WTICO/USD"].ask) != 1 || bars["WTICO/USD"].ask[0].Open != 10.02 {
		t.Errorf("bars %+v, %v", bars, err)
	}
	if _, err := loadPanelBars([]byte("instrument\n")); err == nil || !strings.Contains(err.Error(), "header") {
		t.Errorf("wrong header: %v", err)
	}
}

func TestParsePanelSpecRefusals(t *testing.T) {
	good := string(mustRead(t, frozenPanel))
	if _, err := ParsePanelSpec([]byte(good)); err != nil {
		t.Fatal(err)
	}
	value := func(key, from, to string) [2]string {
		return [2]string{`"` + key + "\": {\n      \"value\": " + from, `"` + key + "\": {\n      \"value\": " + to}
	}
	for name, edit := range map[string][2]string{
		"unknown field":      {`"id": "PANEL",`, `"id": "PANEL", "extra": 1,`},
		"unlabelled seed":    {"\"value\": 316,\n      \"label\": \"assumed\"", "\"value\": 316,\n      \"label\": \"\""},
		"unlabelled success": {`"label": "measured"`, `"label": "guessed"`},
		"no source":          {`"source": "issue 429 Decided approach, Decisions: at least 30 runs"`, `"source": ""`},
		"fractional reps":    value("bootstrapReps", "2000", "0.5"),
		"zero block":         value("blockDays", "5", "0"),
		"zero gap":           value("minGapSeconds", "300", "0"),
		"zero runs":          value("minRuns", "30", "0"),
		"zero days":          value("minDays", "20", "0"),
		"excursion":          value("excursionSpreads", "4", "0"),
		"fractional seed":    value("seed", "316", "31.6"),
		"negative seed":      value("seed", "316", "-1"),
		"candle duration":    {`"M1": 60`, `"M1": 0`},
	} {
		bad := strings.Replace(good, edit[0], edit[1], 1)
		if bad == good {
			t.Fatalf("%s: edit did not change the spec", name)
		}
		if _, err := ParsePanelSpec([]byte(bad)); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	// removing any one label is refused, so no value of the frozen spec is unlabelled
	labels := strings.Count(good, `"label": `)
	if want := len(panelSpec(t).declared()); labels != want {
		t.Errorf("the spec holds %d labels, the report declares %d", labels, want)
	}
}
