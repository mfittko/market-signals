package research

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/backtest"
)

type testBar struct {
	at  time.Time
	bid [4]float64
	ask [4]float64
}

func quoteBar(at time.Time) testBar {
	return testBar{at.UTC(), [4]float64{80, 81, 79, 80}, [4]float64{80.05, 81.05, 79.05, 80.05}}
}

func nyBars(y int, m time.Month, d, startH, startMin, endH, endMin int) []testBar {
	var out []testBar
	end := time.Date(y, m, d, endH, endMin, 0, 0, newYork)
	for t := time.Date(y, m, d, startH, startMin, 0, 0, newYork); t.Before(end); t = t.Add(time.Minute) {
		out = append(out, quoteBar(t))
	}
	return out
}

func testCSV(bars []testBar) []byte {
	var b bytes.Buffer
	b.WriteString(strings.Join(header, ",") + "\n")
	for _, c := range bars {
		fmt.Fprintf(&b, "WTICO/USD,M1,%s,%.3f,%.3f,%.3f,%.3f,%.3f,%.3f,%.3f,%.3f,%d\n",
			c.at.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			c.bid[0], c.bid[1], c.bid[2], c.bid[3], c.ask[0], c.ask[1], c.ask[2], c.ask[3], 1)
	}
	return b.Bytes()
}

func testSpecJSON(data []byte) []byte {
	sum := sha256.Sum256(data)
	return []byte(fmt.Sprintf(`{"instrument":{"name":"WTICO/USD","quoteCurrency":"USD"},"feed":{"granularity":"M1","barSeconds":60,"barTime":{"rule":"synthetic","label":"assumed","source":"test"},"prices":{"rule":"synthetic","label":"assumed","source":"test"}},"dataset":{"path":"synthetic.csv","sha256":"%s","rows":%d,"first":"2025-01-01T00:00:00Z","last":"2025-01-01T00:00:00Z"},"experiment":{"id":"E0-test","strategy":{"supertrendPeriod":10,"supertrendMult":3,"stopAtr":1.5,"rr":2,"maxBars":200},"costs":{"spread":{"rule":"test","label":"assumed","source":"test"},"commission":{"value":0,"label":"assumed","source":"test"},"financingBasis":{"value":0.047,"label":"assumed","source":"test"},"financingMarkup":{"value":0.025,"label":"assumed","source":"test"},"financingRollover":{"rule":"test","label":"assumed","source":"test"}},"timing":{"decisionDelayMs":{"value":2212,"label":"measured","source":"test"}}}}`,
		hex.EncodeToString(sum[:]), len(data)))
}

func nyDecision(y int, m time.Month, d, h, min int) string {
	return time.Date(y, m, d, h, min, 0, 0, newYork).UTC().Format(time.RFC3339)
}

func planFor(decision string, hold int, stop, target float64) []byte {
	return []byte(fmt.Sprintf(`{"instrument":"WTICO/USD","side":"long","entry":70,"stop":%g,"target":%g,"holdMinutes":%d,"decision":%q}`, stop, target, hold, decision))
}

func runReplay(t *testing.T, bars []testBar, plan []byte) Result {
	t.Helper()
	data := testCSV(bars)
	res, err := Sessions(testSpecJSON(data), plan, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReplayCutoffUsesTheBarEnd(t *testing.T) {
	var bars []backtest.Candle
	for m := 0; m <= 3; m++ {
		bars = append(bars, backtest.Candle{Time: time.Date(2025, 2, 3, 10, m, 0, 0, time.UTC)})
	}
	for _, c := range []struct {
		decision string
		last     int
	}{{"2025-02-03T10:03:00Z", 2}, {"2025-02-03T10:02:59Z", 1}} {
		dec, _ := time.Parse(time.RFC3339, c.decision)
		got, _ := cutAt(bars, bars, dec, time.Minute)
		if len(got) == 0 || !got[len(got)-1].Time.Equal(bars[c.last].Time) {
			t.Fatalf("decision %s: last kept bar is not %s", c.decision, bars[c.last].Time)
		}
	}
}

func TestReplayClockUsesNewYorkSummerTime(t *testing.T) {
	bars := append(nyBars(2025, 3, 7, 10, 1, 10, 11), nyBars(2025, 3, 10, 10, 1, 10, 11)...)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 11, 10, 0), 10, 69.65, 70.7))
	if len(res.Sessions) != 2 {
		t.Fatalf("sessions %+v, want two", res.Sessions)
	}
	// 10:00 New York is 15:00 UTC on 2025-03-07 and 14:00 UTC on 2025-03-10;
	// with the 2,212 ms delay the entry bars open at 15:01 UTC and 14:01 UTC.
	want := []time.Time{time.Date(2025, 3, 7, 15, 1, 0, 0, time.UTC), time.Date(2025, 3, 10, 14, 1, 0, 0, time.UTC)}
	for i, w := range want {
		if !res.Sessions[i].Entry.Equal(w) {
			t.Errorf("session %d enters at %s, want %s", i, res.Sessions[i].Entry, w)
		}
	}
}

func TestReplayCountsEveryDateAndTheSumMatches(t *testing.T) {
	var bars []testBar
	bars = append(bars, nyBars(2025, 3, 6, 10, 1, 10, 11)...)
	q := nyBars(2025, 3, 7, 10, 1, 10, 11)
	q[4].bid[3] = math.NaN()
	bars = append(bars, q...)
	bars = append(bars, nyBars(2025, 3, 9, 10, 1, 10, 5)...)
	bars = append(bars, append(nyBars(2025, 3, 10, 10, 1, 10, 4), nyBars(2025, 3, 10, 10, 10, 10, 11)...)...)
	bars = append(bars, nyBars(2025, 3, 11, 10, 7, 10, 17)...)
	bars = append(bars, nyBars(2025, 3, 12, 10, 1, 10, 11)...)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 13, 10, 0), 10, 69.65, 70.7))
	if res.Mode != "retrospective" || res.ExaminedDates != 7 {
		t.Fatalf("mode %q, examined %d; want retrospective and 7", res.Mode, res.ExaminedDates)
	}
	for _, code := range []string{"closed", "no_entry", "quote", "gap", "short"} {
		if res.Excluded[code] != 1 {
			t.Errorf("excluded %s = %d, want 1 (all %v)", code, res.Excluded[code], res.Excluded)
		}
	}
	sum := len(res.Sessions)
	for _, n := range res.Excluded {
		sum += n
	}
	if sum != res.ExaminedDates || len(res.Sessions) != 2 || res.Sessions[0].Date != "2025-03-06" || res.Sessions[1].Date != "2025-03-12" {
		t.Fatalf("sum %d, examined %d, sessions %+v", sum, res.ExaminedDates, res.Sessions)
	}
	for _, s := range res.Sessions {
		if s.MissingMinutes != 0 {
			t.Errorf("session %s missing %d minutes, want 0", s.Date, s.MissingMinutes)
		}
	}
}

func TestReplayIgnoresRowsAfterTheDecision(t *testing.T) {
	bars := nyBars(2025, 3, 7, 10, 1, 10, 11)
	dec := nyDecision(2025, 3, 8, 10, 0)
	base := runReplay(t, bars, planFor(dec, 10, 69.65, 70.7))
	later := append([]testBar(nil), bars...)
	for _, at := range []time.Time{time.Date(2025, 3, 8, 15, 5, 0, 0, time.UTC), time.Date(2025, 3, 8, 15, 6, 0, 0, time.UTC)} {
		c := quoteBar(at)
		c.bid, c.ask = [4]float64{math.NaN(), 1000, -5, 999}, [4]float64{1, 2, 3, 4}
		later = append(later, c)
	}
	ext := runReplay(t, later, planFor(dec, 10, 69.65, 70.7))
	if !reflect.DeepEqual(base.Sessions, ext.Sessions) || !reflect.DeepEqual(base.Excluded, ext.Excluded) || base.ExaminedDates != ext.ExaminedDates {
		t.Fatalf("later rows changed the result: base %+v, extended %+v", base, ext)
	}
}

func TestReplayIgnoresStopAndTarget(t *testing.T) {
	first := nyBars(2025, 3, 6, 10, 1, 10, 3)
	first[1].bid[2], first[1].ask[2] = 1, 1.05
	bars := append(first, nyBars(2025, 3, 6, 10, 8, 10, 11)...)
	dec := nyDecision(2025, 3, 7, 10, 0)
	a := runReplay(t, bars, planFor(dec, 10, 69.65, 70.7))
	b := runReplay(t, bars, planFor(dec, 10, 60, 100))
	if len(a.Sessions) != 1 || a.Sessions[0].MissingMinutes != 5 {
		t.Fatalf("setup: sessions %+v, want one with five missing minutes", a.Sessions)
	}
	if !reflect.DeepEqual(a.Sessions, b.Sessions) || !reflect.DeepEqual(a.Excluded, b.Excluded) || a.ExaminedDates != b.ExaminedDates {
		t.Fatalf("stop and target changed the sessions: %+v vs %+v", a, b)
	}
}

func TestReplayMissingMinuteLimits(t *testing.T) {
	var bars []testBar
	bars = append(bars, nyBars(2025, 3, 3, 10, 6, 10, 16)...)
	bars = append(bars, nyBars(2025, 3, 4, 10, 7, 10, 17)...)
	bars = append(bars, append(nyBars(2025, 3, 5, 10, 1, 10, 3), nyBars(2025, 3, 5, 10, 8, 10, 11)...)...)
	bars = append(bars, append(nyBars(2025, 3, 6, 10, 1, 10, 3), nyBars(2025, 3, 6, 10, 9, 10, 11)...)...)
	bars = append(bars, nyBars(2025, 3, 7, 10, 1, 10, 6)...)
	bars = append(bars, nyBars(2025, 3, 8, 10, 1, 10, 5)...)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 9, 10, 0), 10, 69.65, 70.7))
	if res.ExaminedDates != 6 || res.Excluded["no_entry"] != 1 || res.Excluded["gap"] != 1 || res.Excluded["short"] != 1 || len(res.Sessions) != 3 {
		t.Fatalf("examined %d, excluded %v, sessions %+v", res.ExaminedDates, res.Excluded, res.Sessions)
	}
	for i, date := range []string{"2025-03-03", "2025-03-05", "2025-03-07"} {
		if res.Sessions[i].Date != date || res.Sessions[i].MissingMinutes != 5 {
			t.Errorf("session %d = %+v, want %s with 5 missing minutes", i, res.Sessions[i], date)
		}
	}
}

func TestReplayBadQuotesGetQuoteAndDoNotStop(t *testing.T) {
	var bars []testBar
	nan := nyBars(2025, 3, 3, 10, 1, 10, 11)
	nan[4].bid[3] = math.NaN()
	bars = append(bars, nan...)
	crossed := nyBars(2025, 3, 4, 10, 1, 10, 11)
	crossed[2].ask[0] = crossed[2].bid[0] - 0.05
	bars = append(bars, crossed...)
	below := nyBars(2025, 3, 5, 10, 1, 10, 11)
	below[3].bid[1] = below[3].bid[3] - 0.5
	bars = append(bars, below...)
	bars = append(bars, nyBars(2025, 3, 6, 10, 1, 10, 11)...)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 7, 10, 0), 10, 69.65, 70.7))
	if res.Excluded["quote"] != 3 || len(res.Sessions) != 1 || res.Sessions[0].Date != "2025-03-06" {
		t.Fatalf("excluded %v, sessions %+v; want three quote and 2025-03-06", res.Excluded, res.Sessions)
	}
}

func TestReplayRefusesBadPlans(t *testing.T) {
	bars := nyBars(2025, 3, 6, 10, 1, 10, 11)
	data := testCSV(bars)
	spec := testSpecJSON(data)
	base := `{"instrument":"WTICO/USD","side":"long","entry":70,"stop":69.65,"target":70.7,"holdMinutes":120,"decision":"2025-03-07T15:00:00Z"}`
	shortBase := strings.Replace(base, `"side":"long"`, `"side":"short"`, 1)
	shortStop := strings.Replace(shortBase, `"stop":69.65`, `"stop":70.5`, 1)
	for _, c := range []struct {
		name, plan, field, recovery string
	}{
		{"unknown field", strings.TrimSuffix(base, "}") + `,"trailingStop":1}`, "trailingStop", "remove the field"},
		{"bad side", strings.Replace(base, `"side":"long"`, `"side":"flat"`, 1), "side", "long"},
		{"zero entry", strings.Replace(base, `"entry":70`, `"entry":0`, 1), "entry", "positive"},
		{"negative stop", strings.Replace(base, `"stop":69.65`, `"stop":-1`, 1), "stop", "positive"},
		{"zero target", strings.Replace(base, `"target":70.7`, `"target":0`, 1), "target", "positive"},
		{"stop above long entry", strings.Replace(base, `"stop":69.65`, `"stop":70.1`, 1), "stop", "below"},
		{"target below long entry", strings.Replace(base, `"target":70.7`, `"target":69.9`, 1), "target", "above"},
		{"short stop below entry", strings.Replace(shortBase, `"stop":69.65`, `"stop":69.5`, 1), "stop", "above"},
		{"short target above entry", strings.Replace(shortStop, `"target":70.7`, `"target":70.8`, 1), "target", "below"},
		{"hold zero", strings.Replace(base, `"holdMinutes":120`, `"holdMinutes":0`, 1), "holdMinutes", "1 to 1380"},
		{"hold too long", strings.Replace(base, `"holdMinutes":120`, `"holdMinutes":1381`, 1), "holdMinutes", "1 to 1380"},
		{"missing decision", strings.Replace(base, `,"decision":"2025-03-07T15:00:00Z"`, ``, 1), "decision", "RFC 3339"},
		{"malformed decision", strings.Replace(base, `"decision":"2025-03-07T15:00:00Z"`, `"decision":"2025-03-07"`, 1), "decision", "RFC 3339"},
		{"wrong instrument", strings.Replace(base, `"WTICO/USD"`, `"BCO/USD"`, 1), "instrument", "WTICO/USD"},
	} {
		_, err := Sessions(spec, []byte(c.plan), bytes.NewReader(data))
		if err == nil || !strings.Contains(err.Error(), c.field) || !strings.Contains(err.Error(), c.recovery) {
			t.Errorf("%s: err %v does not name field %q and recovery %q", c.name, err, c.field, c.recovery)
		}
	}
}

func TestReplayRefusesNonObjectPlan(t *testing.T) {
	bars := nyBars(2025, 3, 6, 10, 1, 10, 11)
	data := testCSV(bars)
	spec := testSpecJSON(data)
	for _, plan := range []string{"null", `[]`, `42`, `"plan"`} {
		_, err := Sessions(spec, []byte(plan), bytes.NewReader(data))
		if err == nil || !strings.Contains(err.Error(), "plan") || !strings.Contains(err.Error(), "JSON object") || !strings.Contains(err.Error(), "correct or remove the plan file") {
			t.Errorf("plan %s: err %v does not name the plan and the recovery", plan, err)
		}
	}
	_, err := Sessions(spec, []byte("{"), bytes.NewReader(data))
	if err == nil || !strings.Contains(err.Error(), "plan") || !strings.Contains(err.Error(), "unexpected end of JSON input") || !strings.Contains(err.Error(), "correct the plan file") {
		t.Errorf("plan { : err %v does not name the plan and the recovery", err)
	}
}

func TestReplayZeroSessionsIsValid(t *testing.T) {
	bars := nyBars(2025, 3, 6, 8, 0, 9, 0)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 7, 10, 0), 10, 69.65, 70.7))
	if res.ExaminedDates != 1 || len(res.Sessions) != 0 || res.Excluded["closed"] != 1 || res.Excluded == nil || res.Excluded["quote"] != 0 {
		t.Fatalf("got %+v, want one examined date, zero sessions, one closed and zero counts", res)
	}
}

func TestReplayDecisionBeforeFirstBarExaminesNoDate(t *testing.T) {
	bars := nyBars(2025, 3, 6, 10, 1, 10, 11)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 6, 9, 0), 10, 69.65, 70.7))
	if res.ExaminedDates != 0 || len(res.Sessions) != 0 {
		t.Fatalf("examined %d, sessions %+v; want 0 examined dates and no sessions", res.ExaminedDates, res.Sessions)
	}
	for _, code := range []string{"closed", "no_entry", "quote", "gap", "short"} {
		if n, ok := res.Excluded[code]; !ok || n != 0 {
			t.Errorf("excluded %s = %d (present %v), want 0", code, n, ok)
		}
	}
}

func TestReplayClosedAndNoEntryUseTheHoldWindow(t *testing.T) {
	bars := nyBars(2025, 1, 5, 18, 0, 18, 11)
	dec := nyDecision(2025, 1, 6, 10, 0)
	closed := runReplay(t, bars, planFor(dec, 10, 69.65, 70.7))
	if closed.ExaminedDates != 1 || closed.Excluded["closed"] != 1 || closed.Excluded["no_entry"] != 0 || len(closed.Sessions) != 0 {
		t.Fatalf("hold 10: examined %d, excluded %v, sessions %+v; want one closed date and no session", closed.ExaminedDates, closed.Excluded, closed.Sessions)
	}
	noEntry := runReplay(t, bars, planFor(dec, 600, 69.65, 70.7))
	if noEntry.ExaminedDates != 1 || noEntry.Excluded["no_entry"] != 1 || noEntry.Excluded["closed"] != 0 || len(noEntry.Sessions) != 0 {
		t.Fatalf("hold 600: examined %d, excluded %v, sessions %+v; want one no_entry date and no session", noEntry.ExaminedDates, noEntry.Excluded, noEntry.Sessions)
	}
}

func TestReplayHorizonAfterTheDecisionIsShort(t *testing.T) {
	// 2025-03-09 has 23 hours in New York. The horizon from 2025-03-08 10:01 ends
	// at 2025-03-09 10:01, and only one minute is missing at its end.
	bars := nyBars(2025, 3, 8, 10, 1, 34, 0)
	res := runReplay(t, bars, planFor(nyDecision(2025, 3, 9, 10, 0), 1380, 69.65, 70.7))
	if res.ExaminedDates != 1 || res.Excluded["short"] != 1 || len(res.Sessions) != 0 {
		t.Fatalf("examined %d, excluded %v, sessions %+v; want one short date and no session", res.ExaminedDates, res.Excluded, res.Sessions)
	}
}

func TestReplayEntryBarOnNextDateAtMidnight(t *testing.T) {
	for _, c := range []struct {
		name  string
		y     int
		m     time.Month
		d     int
		entry time.Time
	}{
		{"winter", 2025, 1, 15, time.Date(2025, 1, 15, 5, 0, 0, 0, time.UTC)},
		{"summer", 2025, 7, 16, time.Date(2025, 7, 16, 4, 0, 0, 0, time.UTC)},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := time.Date(c.y, c.m, c.d, 0, 0, 0, 0, newYork).AddDate(0, 0, -1)
			bars := nyBars(prev.Year(), prev.Month(), prev.Day(), 23, 58, 23, 59)
			bars = append(bars, nyBars(c.y, c.m, c.d, 0, 0, 0, 10)...)
			res := runReplay(t, bars, planFor(nyDecision(c.y, c.m, c.d, 23, 59), 10, 69.65, 70.7))
			wantDate := prev.Format("2006-01-02")
			if res.ExaminedDates != 1 || len(res.Sessions) != 1 {
				t.Fatalf("examined %d, sessions %+v; want one examined date and one session", res.ExaminedDates, res.Sessions)
			}
			got := res.Sessions[0]
			if got.Date != wantDate || !got.Entry.Equal(c.entry) || got.MissingMinutes != 0 {
				t.Fatalf("session %+v, want date %s, entry %s and 0 missing minutes", got, wantDate, c.entry)
			}
		})
	}
}

func TestReplayLastDateAtMidnightIgnoresBarsAfterDecision(t *testing.T) {
	bars := nyBars(2025, 1, 14, 23, 58, 23, 59)
	bars = append(bars, quoteBar(time.Date(2025, 1, 15, 23, 59, 0, 0, newYork)))
	bars = append(bars, quoteBar(time.Date(2025, 1, 16, 0, 0, 0, 0, newYork)))
	res := runReplay(t, bars, planFor(nyDecision(2025, 1, 15, 23, 59), 10, 69.65, 70.7))
	if res.ExaminedDates != 1 || res.Excluded["closed"] != 1 || len(res.Sessions) != 0 {
		t.Fatalf("examined %d, excluded %v, sessions %+v; want one closed date and no session", res.ExaminedDates, res.Excluded, res.Sessions)
	}
}
