package watch

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func candle(open, high, low, close, volume float64) indicator.Candle {
	return indicator.Candle{Open: open, High: high, Low: low, Close: close, Volume: volume}
}

// flat repeats a bar with a range of 10 around price and a volume of 100.
func flat(n int, price float64) []indicator.Candle {
	return slices.Repeat([]indicator.Candle{candle(price, price+5, price-5, price, 100)}, n)
}

// move appends one bar per close. Each bar starts at the previous close and has a true range of 10.
func move(bars []indicator.Candle, volume float64, closes ...float64) []indicator.Candle {
	bars = slices.Clone(bars)
	for _, c := range closes {
		prev := bars[len(bars)-1].Close
		high := max(prev, c)
		bars = append(bars, candle(prev, high, high-10, c, volume))
	}
	return bars
}

// rally is 30 flat bars at 40, six bars up to 100 and 25 flat bars. Its ATR is exactly 10 and its last supertrend line
// is exactly 70. The bar at impulseIndex is the second bar of the rise.
func rally() []indicator.Candle {
	return append(move(flat(30, 40), 100, 50, 60, 70, 80, 90, 100), flat(25, 100)...)
}

const impulseIndex = 31

// stamp gives the bars consecutive minutes, so that the last one closes at end.
func stamp(end time.Time, bars []indicator.Candle) ([]indicator.Candle, []time.Time) {
	bars = slices.Clone(bars)
	times := make([]time.Time, len(bars))
	for i := range bars {
		times[i] = end.Add(time.Duration(i-len(bars)) * time.Minute)
		bars[i].Time = times[i].Format(time.RFC3339)
	}
	return bars, times
}

func mirror(bars []indicator.Candle) []indicator.Candle {
	bars = slices.Clone(bars)
	for i, b := range bars {
		bars[i].Open, bars[i].High, bars[i].Low, bars[i].Close = 200-b.Open, 200-b.Low, 200-b.High, 200-b.Close
	}
	return bars
}

// micro maps prices to an FX level with an ATR of 10/2^20, below 0.0001. A power of two keeps the values exact.
func micro(bars []indicator.Candle) []indicator.Candle {
	bars = slices.Clone(bars)
	scale := func(p float64) float64 { return 1 + p/(1<<20) }
	for i, b := range bars {
		bars[i].Open, bars[i].High, bars[i].Low, bars[i].Close = scale(b.Open), scale(b.High), scale(b.Low), scale(b.Close)
	}
	return bars
}

func TestRules(t *testing.T) {
	wide := func(c float64) indicator.Candle { return candle(c, 110, 98, c, 100) }
	// RSI14 of overbought and neutral is about 70.03 and 69.97. Unchanged closes keep it.
	stretched := func(top float64) []indicator.Candle {
		bars := []indicator.Candle{wide(100), wide(top)}
		return append(bars, slices.Repeat([]indicator.Candle{wide(top - 3)}, 23)...)
	}
	overbought, neutral := stretched(107.01), stretched(106.99)
	// With ten more bars and the two quiet bars, RSI14 rounds to exactly 70, and to exactly 30 when mirrored.
	limit := append(stretched(107), slices.Repeat([]indicator.Candle{wide(104)}, 10)...)
	quiet := func(bars []indicator.Candle, v1, c1, v2, c2 float64) []indicator.Candle {
		return append(slices.Clone(bars), candle(c1, max(110, c1), 98, c1, v1), candle(c2, max(110, c2), 98, c2, v2))
	}
	// Only the 20 bars before the last one count, so the first high of 120 does not.
	spike := func(high, volume float64) []indicator.Candle {
		bars := append([]indicator.Candle{candle(100, 120, 80, 100, 100)}, flat(20, 100)...)
		return append(bars, candle(100, high, 96, 100, volume))
	}
	dip := func(low float64) []indicator.Candle { return append(rally(), candle(100, 105, low, 100, 100)) }

	for _, c := range []struct {
		name                 string
		bars                 []indicator.Candle
		confirmed, pullbacks int
		openMinutes          int     // from the opening to the close of the last bar, 5 when 0
		rsi                  float64 // exact RSI14 of the up watch, unchecked when 0
		want                 string
	}{
		{name: "two closes at exactly 0.3 ATR and beyond", bars: move(rally(), 100, 90, 80, 75, 67, 66), want: "reversal"},
		{name: "first close beyond with the ATR of its own bar only", want: "reversal",
			bars: append(move(rally(), 100, 90, 80, 75, 67), candle(67, 200, 60, 60, 100))},
		{name: "one close at exactly 0.3 ATR with ratio 1.5", bars: move(move(rally(), 100, 90, 80, 75), 150, 67), want: "reversal"},
		{name: "one close with a ratio below 1.5", bars: move(move(rally(), 100, 90, 80, 75), 149, 67), want: "observe"},
		{name: "one ordinary close", bars: move(rally(), 100, 90, 80, 75, 67), want: "observe"},
		{name: "two closes just inside 0.3 ATR", bars: move(rally(), 100, 90, 80, 75, 67.01, 67.01), want: "observe"},
		{name: "two closes beyond with one inside between them", bars: move(rally(), 100, 90, 80, 75, 67, 68, 67), want: "observe"},

		{name: "two quiet inside bars", bars: quiet(overbought, 79, 104.01, 79, 104.01), confirmed: 1, want: "exhausted"},
		{name: "a close on the limit of the bar before", bars: quiet(overbought, 79, 104.01, 79, 110), confirmed: 1, want: "exhausted"},
		{name: "RSI at exactly the limit", bars: quiet(limit, 79, 104, 79, 104), confirmed: 1, rsi: 70, want: "exhausted"},
		{name: "RSI on the near side of the limit", bars: quiet(neutral, 79, 103.99, 79, 103.99), confirmed: 1, want: "observe"},
		{name: "first bar at ratio 0.8", bars: quiet(overbought, 80, 104.01, 70, 104.01), confirmed: 1, want: "observe"},
		{name: "second bar above ratio 0.8", bars: quiet(overbought, 70, 104.01, 80, 104.01), confirmed: 1, want: "observe"},
		{name: "first close outside the bar before", bars: quiet(overbought, 79, 111, 79, 108), confirmed: 1, want: "observe"},
		{name: "second close outside the bar before", bars: quiet(overbought, 79, 104.01, 79, 111), confirmed: 1, want: "observe"},
		{name: "quiet inside bars without a confirmation", bars: quiet(overbought, 79, 104.01, 79, 104.01), want: "observe"},

		{name: "close at the impulse open", bars: move(rally()[:33], 100, 60, 50, 40), want: "retraced"},
		{name: "close just short of the impulse open", bars: move(rally()[:33], 100, 60, 50, 40.01), want: "observe"},

		{name: "new extreme at ratio 1.5", bars: spike(106, 150), want: "confirmed"},
		{name: "equal extreme", bars: spike(105, 150), want: "observe"},
		{name: "new extreme just below ratio 1.5", bars: spike(106, 149.9), want: "observe"},
		{name: "third new extreme", bars: spike(106, 150), confirmed: 2, want: "observe"},
		{name: "only 20 bars", bars: spike(106, 150)[2:], want: "observe"},

		{name: "extreme reaches the supertrend line", bars: dip(70), confirmed: 1, want: "pullback"},
		{name: "extreme stops before the supertrend line", bars: dip(70.01), confirmed: 1, want: "observe"},
		{name: "second pullback", bars: dip(70), confirmed: 1, pullbacks: 1, want: "observe"},
		{name: "pullback without a confirmation", bars: dip(70), want: "observe"},
		{name: "supertrend line crossed", bars: move(rally(), 100, 90, 80, 75, 69), confirmed: 1, want: "observe"},

		{name: "29 minutes without a confirmation", bars: rally(), openMinutes: 29, want: "observe"},
		{name: "30 minutes without a confirmation", bars: rally(), openMinutes: 30, want: "unconfirmed"},
		{name: "30 minutes with a confirmation", bars: rally(), confirmed: 1, openMinutes: 30, want: "observe"},
	} {
		for _, side := range []string{"buy", "sell"} {
			for _, fx := range []bool{false, true} {
				raw := c.bars
				if side == "sell" {
					raw = mirror(raw)
				}
				if fx {
					raw = micro(raw)
				}
				bars, times := stamp(start, raw)
				opening := Alert{"M1", times[0].Add(-time.Hour), "volume-impulse", side}
				if len(bars) > impulseIndex {
					opening.BarTime = times[impulseIndex]
				}
				if c.openMinutes == 0 {
					c.openMinutes = 5
				}
				p := progress{opening, start.Add(-time.Duration(c.openMinutes) * time.Minute), c.confirmed, c.pullbacks}
				got, in, err := decide(bars, times, p, opening)
				check(t, err)
				if got != c.want {
					t.Errorf("%s, %s, fx %v: %s, want %s (%+v)", c.name, side, fx, got, c.want, in)
				}
				rsi := c.rsi
				if side == "sell" {
					rsi = 100 - rsi
				}
				if c.rsi != 0 && *in.RSI != rsi {
					t.Errorf("%s, %s, fx %v: RSI %v, want exactly %v", c.name, side, fx, *in.RSI, rsi)
				}
			}
		}
	}
}

func TestJudgedAlertRestrictsTheReversal(t *testing.T) {
	bars, times := stamp(start, move(move(rally(), 100, 90, 80, 75), 150, 67))
	n := len(bars) - 1
	p := progress{opening: Alert{"M1", times[impulseIndex], "volume-impulse", "buy"}, openedAt: times[n-4]}
	flip := func(at time.Time) Alert { return Alert{"M1", at, "supertrend-flip", "sell"} }
	for name, c := range map[string]struct {
		judged Alert
		line   bool
		want   string
	}{
		"opening impulse":                       {p.opening, true, "reversal"},
		"sell flip of the same bar":             {flip(times[n]), true, "observe"},
		"buy flip of the same bar":              {Alert{"M1", times[n], "supertrend-flip", "buy"}, false, "observe"},
		"M5 impulse that closes with this bar":  {Alert{"M5", times[n].Add(-4 * time.Minute), "volume-impulse", "buy"}, false, "observe"},
		"M5 impulse that closes one bar before": {Alert{"M5", times[n].Add(-5 * time.Minute), "volume-impulse", "buy"}, true, "reversal"},
	} {
		got, in, err := decide(bars, times, p, c.judged)
		check(t, err)
		if got != c.want || (in.Line != nil) != c.line || in.Judged != c.judged {
			t.Errorf("%s: %s, want %s (%+v)", name, got, c.want, in)
		}
	}

	// The wick lifts the supertrend line of a buy bar far above its close. The bar of the alert still does not count.
	bars, times = stamp(start, append(mirror(rally()), candle(100, 1000, 100, 131, 150)))
	n = len(bars) - 1
	p = progress{opening: Alert{"M1", times[n], "volume-impulse", "buy"}, openedAt: times[n]}
	got, in, err := decide(bars, times, p, p.opening)
	check(t, err)
	if got != "confirmed" || *in.Line-bars[n].Close < 0.3**in.ATR {
		t.Errorf("bar of the alert: %s (%+v)", got, in)
	}
}

func TestZeroATRGivesNoReversal(t *testing.T) {
	bars, times := stamp(start, slices.Repeat([]indicator.Candle{candle(100, 100, 100, 100, 100)}, 40))
	opening := Alert{"M1", times[20], "volume-impulse", "buy"}
	got, in, err := decide(bars, times, progress{opening: opening, openedAt: times[21]}, opening)
	check(t, err)
	if got == "reversal" || *in.ATR != 0 || *in.Line != 100 {
		t.Fatalf("%s %+v", got, in)
	}
}

func TestTickReadsTheSignalWindowOnly(t *testing.T) {
	d := testutil.DB(t)
	s := impulse(start)
	check(t, Impulse(t.Context(), d, start, &s))
	bars, _ := stamp(start.Add(time.Minute), append([]indicator.Candle{candle(1e60, 1e60, 0, 1e60, 100)}, flat(500, 100)...))
	tickAt(t, d, 1, bars)
	if _, audits := stored(t, d); *audits[0][0].Inputs.ATR != 10 {
		t.Fatalf("a bar before the window changed the inputs: %+v", audits[0][0].Inputs)
	}
}

func TestMissingInputsAreNil(t *testing.T) {
	bars, times := stamp(start, flat(3, 100))
	opening := Alert{"M1", times[0], "volume-impulse", "buy"} // its first bar is before the window
	got, in, err := decide(bars, times, progress{opening: opening, openedAt: times[1]}, opening)
	check(t, err)
	if got != "observe" || in != (Inputs{Judged: opening}) {
		t.Fatalf("%s %+v", got, in)
	}
}

func TestMessage(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	at := time.Date(2026, 10, 1, 6, 1, 0, 0, time.UTC)
	for _, c := range []struct {
		signal, decision string
		in               Inputs
		want             string
	}{
		{"buy", "confirmed", Inputs{VolumeRatio: v(1.84)}, "WTICO/USD UP confirmed @ 92.41: 20-bar high on 1.8x volume"},
		{"sell", "confirmed", Inputs{VolumeRatio: v(1.84)}, "WTICO/USD DOWN confirmed @ 92.41: 20-bar low on 1.8x volume"},
		{"buy", "pullback", Inputs{Supertrend: v(92.21)}, "WTICO/USD UP intact @ 92.41: pullback held the supertrend line 92.21"},
		{"buy", "reversal", Inputs{Judged: Alert{"M1", at, "supertrend-flip", "sell"}, Line: v(92.25), ATR: v(0.25)},
			"WTICO/USD UP again @ 92.41: M1 sell flip of 06:01 UTC invalidated, 0.64 ATR beyond 92.25"},
		{"buy", "reversal", Inputs{Judged: Alert{"M5", at, "volume-impulse", "buy"}, Line: v(92.61), ATR: v(0.25)},
			"WTICO/USD DOWN reversal @ 92.41: M5 buy impulse of 06:01 UTC invalidated, 0.80 ATR beyond 92.61"},
		{"sell", "reversal", Inputs{Judged: Alert{"M1", at, "volume-impulse", "sell"}, Line: v(92.25), ATR: v(0.25)},
			"WTICO/USD UP reversal @ 92.41: M1 sell impulse of 06:01 UTC invalidated, 0.64 ATR beyond 92.25"},
		{"buy", "exhausted", Inputs{RSI: v(74.12)}, "WTICO/USD UP exhausted @ 92.41: two quiet inside bars, RSI 74.1"},
		{"buy", "retraced", Inputs{}, ""},
		{"buy", "unconfirmed", Inputs{}, ""},
		{"buy", "observe", Inputs{}, ""},
	} {
		w := Watch{Instrument: wti, Triggers: []Trigger{{Signal: c.signal}}}
		if got := Message(w, Entry{Candle: indicator.Candle{Close: 92.41}, Decision: c.decision, Inputs: c.in}); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.signal, c.decision, got, c.want)
		}
	}
}

// openWatch opens a buy watch at start with the rally before it. The impulse is the second bar of the rise.
func openWatch(t *testing.T) (*sql.DB, []indicator.Candle) {
	t.Helper()
	d := testutil.DB(t)
	bars, times := stamp(start, rally())
	s := impulse(times[impulseIndex].Add(time.Minute))
	check(t, Impulse(t.Context(), d, start, &s))
	return d, bars
}

// after appends b as the bar that closes the given minutes after the opening.
func after(bars []indicator.Candle, minutes int, b indicator.Candle) []indicator.Candle {
	b.Time = start.Add(time.Duration(minutes-1) * time.Minute).Format(time.RFC3339)
	return append(slices.Clone(bars), b)
}

func tickAt(t *testing.T, d *sql.DB, minutes int, bars []indicator.Candle) {
	t.Helper()
	check(t, Tick(t.Context(), d, start.Add(time.Duration(minutes)*time.Minute), "EUR_USD", bars))
}

func joinAt(t *testing.T, d *sql.DB, minutes int) {
	t.Helper()
	now := start.Add(time.Duration(minutes) * time.Minute)
	s := impulse(now)
	check(t, Impulse(t.Context(), d, now, &s))
}

// expect checks the only watch, the decision of each row and the minutes from the opening to the last decided close.
func expect(t *testing.T, d *sql.DB, state, outcome string, deadline, last int, counts map[string]int) {
	t.Helper()
	ws, audits := stored(t, d)
	got := map[string]int{}
	for i, e := range audits[0] {
		if i > 0 && e.Time <= audits[0][i-1].Time {
			t.Errorf("row %s follows %s", e.Time, audits[0][i-1].Time)
		}
		if e.Decision != "observe" {
			got[e.Decision]++
		}
	}
	lastClose := barTime(t, audits[0][len(audits[0])-1].Time).Add(time.Minute)
	if len(ws) != 1 || ws[0].State != state || ws[0].Outcome != outcome ||
		ws[0].Deadline != db.TS(start.Add(time.Duration(deadline)*time.Minute)) || lastClose != start.Add(time.Duration(last)*time.Minute) {
		t.Errorf("watch %+v, last close %s; want %s/%s, deadline +%d, last close +%d", ws, lastClose, state, outcome, deadline, last)
	}
	for decision, n := range counts {
		if got[decision] != n {
			t.Errorf("%d %s rows, want %d", got[decision], decision, n)
		}
	}
	if len(got) != len(counts) {
		t.Errorf("decisions %v, want %v", got, counts)
	}
}

var (
	confirming = candle(100, 106, 96, 100, 200)
	pullback   = candle(100, 105, 60, 100, 200)
)

func TestUpdateBudgetAndDeadline(t *testing.T) {
	d, bars := openWatch(t)
	bars = after(bars, 1, confirming)
	bars = after(bars, 2, candle(100, 107, 97, 100, 300))
	bars = after(bars, 3, candle(100, 108, 98, 100, 500))
	bars = after(bars, 4, pullback)
	bars = after(bars, 5, pullback)
	tickAt(t, d, 5, bars)
	expect(t, d, "open", "", 94, 5, map[string]int{"confirmed": 2, "pullback": 1})

	t.Run("capped at four hours", func(t *testing.T) {
		d, bars := openWatch(t)
		bars = after(bars, 1, confirming)
		tickAt(t, d, 1, bars)
		joinAt(t, d, 80)
		tickAt(t, d, 165, after(bars, 165, pullback))
		expect(t, d, "open", "", 240, 165, map[string]int{"confirmed": 1, "pullback": 1})
	})
	t.Run("never earlier", func(t *testing.T) {
		d, bars := openWatch(t)
		bars = after(bars, 1, confirming)
		tickAt(t, d, 1, bars)
		joinAt(t, d, 80)
		bars = after(bars, 5, pullback)
		tickAt(t, d, 80, after(bars, 80, candle(100, 105, 95, 100, 150)))
		expect(t, d, "open", "", 170, 80, map[string]int{"confirmed": 1, "pullback": 1})
	})
}

func TestFadeEndsSilently(t *testing.T) {
	for _, c := range []struct {
		granularity string
		impulse     time.Time
		closes      []float64 // of the bars before the opening, after flat bars at 40
	}{
		{"M1", start.Add(-time.Minute), []float64{50, 60}},
		// The first M5 bar opens 11 minutes before the opening. The close of 41 is below the open of every later bar.
		{"M5", start.Add(-6 * time.Minute), []float64{42, 44, 46, 48, 50, 52, 54, 56, 58, 60, 62}},
	} {
		d := testutil.DB(t)
		s := alert.Signal{Instrument: "EUR_USD", Granularity: c.granularity, Kind: "volume-impulse", Signal: "buy", Time: c.impulse}
		check(t, Impulse(t.Context(), d, start, &s))
		bars, _ := stamp(start.Add(4*time.Minute), move(flat(30, 40), 100, append(c.closes, 52, 45, 41, 40)...))
		tickAt(t, d, 3, bars)
		expect(t, d, "open", "", 90, 3, nil)
		tickAt(t, d, 4, bars)
		expect(t, d, "discarded", "retraced", 90, 4, map[string]int{"retraced": 1})
	}

	d, bars := openWatch(t)
	for minute := 1; minute <= 31; minute++ {
		bars = after(bars, minute, flat(1, 100)[0])
		tickAt(t, d, minute, bars)
	}
	expect(t, d, "discarded", "unconfirmed", 90, 30, map[string]int{"unconfirmed": 1})
}

func TestWatchEndsOnceAtTheRightBar(t *testing.T) {
	// The late tick also holds a bar past the four-hour limit, which is never decided.
	for _, now := range []int{240, 245} {
		d, bars := openWatch(t)
		bars = after(bars, 1, confirming)
		tickAt(t, d, 1, bars)
		joinAt(t, d, 80)
		joinAt(t, d, 160)
		for i, b := range move(flat(1, 100), 200, 90, 80, 75)[1:] {
			bars = after(bars, 237+i, b)
		}
		bars = after(bars, 240, candle(75, 75, 65, 60, 1000))
		bars = after(bars, 241, candle(60, 66, 56, 58, 1000))
		for range 2 {
			tickAt(t, d, now, bars)
			expect(t, d, "concluded", "reversal", 240, 240, map[string]int{"confirmed": 1, "pullback": 1, "reversal": 1})
		}
		joinTime := start.Add(time.Duration(now) * time.Minute)
		s := impulse(joinTime)
		check(t, Impulse(t.Context(), d, joinTime, &s))
		if ws, _ := stored(t, d); len(ws) != 2 || ws[1].State != "open" {
			t.Fatalf("an impulse after a conclusion opens no watch: %+v", ws)
		}
	}

	d, bars := openWatch(t)
	bars = after(bars, 1, confirming)
	tickAt(t, d, 1, bars)
	joinAt(t, d, 80)
	joinAt(t, d, 160)
	// The bar at the limit is missing.
	tickAt(t, d, 241, after(after(bars, 239, flat(1, 100)[0]), 241, flat(1, 100)[0]))
	expect(t, d, "discarded", "lifetime", 240, 239, map[string]int{"confirmed": 1})

	d, bars = openWatch(t)
	bars = after(bars, 1, confirming)
	for minute := 2; minute <= 120; minute++ {
		bars = after(bars, minute, flat(1, 100)[0])
	}
	tickAt(t, d, 120, bars)
	expect(t, d, "discarded", "lifetime", 91, 91, map[string]int{"confirmed": 1})
}

func TestNewestSentCounterFlipIsJudged(t *testing.T) {
	d, bars := openWatch(t)
	flip := func(minute int) Alert {
		return Alert{"M1", start.Add(time.Duration(minute-1) * time.Minute), "supertrend-flip", "sell"}
	}
	// The later flip is stored first, so that insertion order cannot hide a missing sort.
	for _, minute := range []int{20, 5} {
		f := flip(minute)
		storeSignal(t, d, alert.Signal{Instrument: "EUR_USD", Granularity: f.Granularity, Time: f.BarTime, Kind: f.Kind, Signal: f.Signal, Notified: 1})
	}
	for minute := 1; minute <= 21; minute++ {
		bars = after(bars, minute, flat(1, 100)[0])
	}
	tickAt(t, d, 21, bars)
	expect(t, d, "open", "", 90, 21, nil)
	_, audits := stored(t, d)
	if len(audits[0]) != 21 {
		t.Fatalf("%d rows, want 21", len(audits[0]))
	}
	for minute, want := range map[int]Alert{5: flip(5), 12: flip(5), 19: flip(5), 20: flip(20), 21: flip(20)} {
		if got := audits[0][minute-1].Inputs.Judged; got != want {
			t.Errorf("minute %d judges %+v, want %+v", minute, got, want)
		}
	}
}

func TestStaleFeedGivesNoConclusion(t *testing.T) {
	d, bars := openWatch(t)
	bars = after(bars, 1, flat(1, 100)[0])
	tickAt(t, d, 1, bars)
	tickAt(t, d, 35, bars)
	expect(t, d, "waiting for data", "", 90, 1, nil)
	for minute := 2; minute <= 35; minute++ {
		bars = after(bars, minute, flat(1, 100)[0])
	}
	tickAt(t, d, 35, bars)
	expect(t, d, "discarded", "unconfirmed", 90, 30, map[string]int{"unconfirmed": 1})
}

func TestTickRefusesUnorderedBars(t *testing.T) {
	d, bars := openWatch(t)
	bars = after(after(bars, 2, confirming), 1, confirming)
	if err := Tick(t.Context(), d, start.Add(2*time.Minute), "EUR_USD", bars); err == nil {
		t.Fatal("bars out of time order accepted")
	}
}
