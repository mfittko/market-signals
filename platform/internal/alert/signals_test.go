package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// The expected values follow the engine's signalOutcomes on the same rows: dir * (close - price) / price * 100,
// rounded to 3 decimals, with prices away from the rounding edges.
func TestRecentSignalsWithOutcomesMatchTheEngine(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	bar := func(i int) time.Time { return t0.Add(time.Duration(i) * 5 * time.Minute) }
	for i := 0; i <= 10; i++ { // close 100 + i
		if _, err := d.ExecContext(ctx, `INSERT INTO candles VALUES ('WTICO/USD','M5',$1,1,1,1,$2,1)`, db.TS(bar(i)), 100+float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		bar          int
		kind, signal string
		price        any
	}
	for _, r := range []row{
		{0, "supertrend-flip", "buy", 100},
		{0, "volume-impulse", "sell", 100},
		{1, "volume-impulse", "sell", 101}, // never the adverse flip of the buy at bar 0
		{3, "supertrend-flip", "sell", 103.5},
		{7, "supertrend-flip", "buy", 107.25},
		{8, "supertrend-flip", "sell", nil},
		{9, "volume-impulse", "buy", 108},
		{10, "volume-impulse", "buy", 0},
	} {
		if _, err := d.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','M5',$1,$2,$3,$4)`,
			db.TS(bar(r.bar)), r.kind, r.signal, r.price); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','H1',$1,'supertrend-flip','buy',1)`, db.TS(bar(10))); err != nil {
		t.Fatal(err)
	}

	rows, err := RecentSignals(ctx, d, "WTICO/USD", "M5", 20)
	if err != nil {
		t.Fatal(err)
	}
	if err := WithOutcomes(ctx, d, rows); err != nil {
		t.Fatal(err)
	}
	f := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return fmt.Sprint(*p)
	}
	var got []string
	for _, s := range rows {
		got = append(got, fmt.Sprintf("%s %s %s out=%s adv=%s open=%v", s.Time.Format("15:04"), s.Kind, s.Signal, f(s.OutcomePct), f(s.AdverseOutcomePct), s.AdverseOpen))
	}
	want := []string{
		"10:50 volume-impulse buy out=null adv=null open=false",   // a zero price
		"10:45 volume-impulse buy out=null adv=1.852 open=true",   // no 6th bar; no later sell flip: to the newest close
		"10:40 supertrend-flip sell out=null adv=null open=false", // a null price
		"10:35 supertrend-flip buy out=null adv=null open=false",  // the next sell flip has a null price
		"10:15 supertrend-flip sell out=-5.314 adv=-3.623 open=false",
		"10:05 volume-impulse sell out=-5.941 adv=-6.188 open=false",
		"10:00 volume-impulse sell out=-6 adv=-7.25 open=false", // an impulse and a flip on one bar: the impulse first
		"10:00 supertrend-flip buy out=6 adv=3.5 open=false",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got\n%v\nwant\n%v", got, want)
	}

	// the newest 3 rows hold 2 impulses, which take no place in the flip limit
	flips, err := RecentFlips(ctx, d, "WTICO/USD", "M5", 3)
	if err != nil || len(flips) != 3 {
		t.Fatalf("the newest 3 flips: %v %+v", err, flips)
	}
	for i, b := range []int{8, 7, 3} {
		if flips[i].Kind != "supertrend-flip" || !flips[i].Time.Equal(bar(b)) {
			t.Fatalf("flip %d: %+v", i, flips[i])
		}
	}

	limited, err := RecentSignals(ctx, d, "WTICO/USD", "M5", 3)
	if err != nil || len(limited) != 3 || !limited[2].Time.Equal(bar(8)) || limited[0].OutcomePct != nil {
		t.Fatalf("the newest 3, without outcomes: %v %+v", err, limited)
	}
}

func TestFilterFailing(t *testing.T) {
	ctx := context.Background()
	const wti, xau = "WTICO/USD", "XAU/USD"
	const down = "filter error: openai HTTP 401"
	const capOne = "filter error: model gateway: cap_reached (https://api.openai.com/v1/chat/completions)"
	const capBoth = "filter error: both failed (claude-code+openai-compatible) [other]: model gateway: cap_reac" // cut at 90 units
	t0 := time.Date(2026, 1, 5, 22, 0, 0, 0, time.UTC)
	type row struct {
		inst, gran      string
		closed          int // minutes from t0 to the close of the bar
		verdict, reason string
	}
	failed := func(closed int) row { return row{wti, "M5", closed, "alert", down} }
	three := []row{failed(5), failed(10), failed(15)}
	after := func(rows ...row) []row { return append(append([]row{}, three...), rows...) }
	for _, tc := range []struct {
		name string
		rows []row
		age  time.Duration // from t0 to now
		want bool
	}{
		{"no rows", nil, time.Hour, false},
		{"two failed close times", three[:2], time.Hour, false},
		{"three failed close times", three, time.Hour, true},
		{"three failures after a verdict", append([]row{{wti, "M5", 0, "suppress", "chop"}}, three...), time.Hour, true},
		{"one flaky call between verdicts", []row{{wti, "M5", 5, "alert", "trend"}, failed(10), {wti, "M5", 15, "suppress", "chop"}}, time.Hour, false},
		{"three timeframes with one close time", []row{{wti, "M5", 60, "alert", down}, {wti, "M15", 60, "alert", down}, {wti, "H1", 60, "alert", down}}, time.Hour, false},
		{"a verdict at the close time of a failure", after(row{xau, "M5", 15, "suppress", "chop"}), time.Hour, false},
		{"two instruments and two timeframes", []row{failed(5), {xau, "M5", 10, "alert", down}, {xau, "H1", 60, "alert", down}}, time.Hour, true},
		{"an H1 verdict that opened first and closed last", after(row{wti, "H1", 60, "suppress", "chop"}), time.Hour, false},
		{"a fallback answer", after(row{wti, "M5", 20, "alert", "trend [fallback: b]"}), time.Hour, false},
		{"the filter is off", after(row{wti, "M5", 20, "unfiltered", ""}), time.Hour, false},
		{"the daily cap, one provider", []row{{wti, "M5", 5, "alert", capOne}, {wti, "M5", 10, "alert", capOne}, {wti, "M5", 15, "alert", capOne}}, time.Hour, false},
		{"the daily cap after midnight UTC", []row{{wti, "M5", 5, "alert", capOne}, {wti, "M5", 10, "alert", capOne}, {wti, "M5", 15, "alert", capOne}}, 3 * time.Hour, false},
		{"the daily cap, two providers", []row{{wti, "M5", 5, "alert", capBoth}, {wti, "M5", 10, "alert", capBoth}, {wti, "M5", 15, "alert", capBoth}}, time.Hour, false},
		{"the daily cap after three failures", after(row{wti, "M5", 20, "alert", capOne}, row{wti, "M5", 25, "alert", capBoth}), time.Hour, true},
		{"rows without a filter verdict", after(row{wti, "M5", 20, "muted", "no-trade"}, row{wti, "M5", 25, "duplicate", ""}, row{wti, "M5", 30, "impulse", "volume"}), time.Hour, true},
		{"the newest failure is 24 hours old", append([]row{failed(-4000), failed(-3000)}, failed(0)), 24 * time.Hour, true},
		{"the newest failure is older", append([]row{failed(-4000), failed(-3000)}, failed(0)), 24*time.Hour + time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testutil.DB(t)
			for _, r := range tc.rows {
				bar, err := domain.GranularityDuration(r.gran)
				if err != nil {
					t.Fatal(err)
				}
				c := &flipCandidate{f: indicator.Flip{Signal: "buy", Price: 70}, at: t0.Add(time.Duration(r.closed)*time.Minute - bar)}
				if err := db.Write(ctx, d, func(tx *sql.Tx) error {
					switch r.verdict {
					case "muted":
						c.reason = r.reason
						return markFlip(ctx, tx, r.inst, r.gran, c)
					case "duplicate":
						c.near = &t0
						return markFlip(ctx, tx, r.inst, r.gran, c)
					case "impulse":
						_, err := tx.Exec(`INSERT INTO signals (instrument, granularity, time, kind, signal, verdict, reason) VALUES (?, ?, ?, 'volume-impulse', 'buy', 'alert', ?)`,
							r.inst, r.gran, db.TS(c.at), r.reason)
						return err
					}
					dec := FlipDecision{Row: Signal{Verdict: &r.verdict}}
					if r.reason != "" {
						dec.Row.Reason = &r.reason
					}
					_, err := commitFlip(ctx, tx, r.inst, r.gran, c, dec)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			got, reason, err := FilterFailing(ctx, d, t0.Add(tc.age))
			if err != nil || got != tc.want {
				t.Fatalf("got %v %v, want %v", got, err, tc.want)
			}
			if got && reason != down {
				t.Fatalf("reason %q, want %q", reason, down)
			}
		})
	}
}

func TestFilterFailingReturnsTheReasonOfTheNewestClose(t *testing.T) {
	ctx, d := context.Background(), testutil.DB(t)
	t0 := time.Date(2026, 1, 5, 22, 0, 0, 0, time.UTC)
	flip := func(inst, gran string, opened int, reason string) {
		t.Helper()
		if _, err := d.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, verdict, reason) VALUES (?, ?, ?, 'supertrend-flip', 'buy', 'alert', ?)`,
			inst, gran, db.TS(t0.Add(time.Duration(opened)*time.Minute)), reason); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string) {
		t.Helper()
		if failing, reason, err := FilterFailing(ctx, d, t0.Add(2*time.Hour)); err != nil || !failing || reason != want {
			t.Fatalf("%s: got %v %q %v, want %q", name, failing, reason, err, want)
		}
	}
	flip("WTICO/USD", "M5", 40, "filter error: a")
	flip("WTICO/USD", "M5", 50, "filter error: b")
	flip("WTICO/USD", "H1", 0, "filter error: d") // opened first and closed last
	check("the newest close", "filter error: d")
	flip("XAU/USD", "M5", 55, "filter error: c")
	flip("XAG/USD", "M5", 55, "filter error: e")
	check("three flips at one close", "filter error: c")
	flip("XAU/USD", "M5", 60, "filter error: model gateway: cap_reached")
	check("a newer flip that the daily cap stopped", "filter error: c")
}

// A sell whose comparison close equals its price has a zero return, never a negative zero, which JSON would write as -0.
func TestWithOutcomesWritesZeroNotNegativeZero(t *testing.T) {
	d := testutil.DB(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if _, err := d.Exec(`INSERT INTO candles VALUES ('WTICO/USD','M1',$1,1,1,1,70,1)`, db.TS(at.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	rows := []Signal{{Instrument: "WTICO/USD", Granularity: "M1", Time: at, Kind: "volume-impulse", Signal: "sell", Price: new(float64)}}
	*rows[0].Price = 70
	if err := WithOutcomes(context.Background(), d, rows); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(rows[0].AdverseOutcomePct); err != nil || string(b) != "0" {
		t.Fatalf("got %s %v", b, err)
	}
}
